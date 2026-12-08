package producer

import (
	"fmt"
	"sync"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"

	"github.com/honestbank/kp/v2/config"
)

// defaultEventsChannelSize is the default of go.events.channel.size in confluent-kafka-go.
const defaultEventsChannelSize = 1_000_000

// clientEventsChannelSize is the buffer of the client's own events channel. serveEvents reads that channel at
// once, so the buffer only smooths a burst of delivery reports.
const clientEventsChannelSize = 1_000

type untypedProducer struct {
	producer *kafka.Producer
	topic    string
	queued   *queuedMessages
	events   chan kafka.Event
	// served is closed when the client is closed and each of its events is counted, and passed on to events
	// unless events was full.
	served chan struct{}
}

// queuedMessages tracks the messages that the client accepted, until their delivery reports arrive.
type queuedMessages struct {
	mu sync.Mutex
	// last is the sequence number of the newest message.
	last uint64
	// count is the number of messages without a delivery report.
	count   int
	flushes map[*flush]struct{}
}

// flush waits for the messages that were queued when it started.
type flush struct {
	// last is the sequence number of the newest message that the flush waits for.
	last uint64
	// remaining is the number of these messages without a delivery report.
	remaining int
	// done is closed when remaining is 0.
	done chan struct{}
}

// queuedMessage is the Opaque that the client gets for a message. The delivery report brings it back, and with it
// the sequence number of the message.
type queuedMessage struct {
	sequence uint64
	// opaque is the Opaque that the caller gave the message.
	opaque any
}

func (q *queuedMessages) add() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last++
	q.count++

	return q.last
}

// remove takes a message out, when its delivery report arrived or when the client refused it.
func (q *queuedMessages) remove(sequence uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.count--
	for f := range q.flushes {
		if sequence > f.last {
			continue
		}
		f.remaining--
		if f.remaining == 0 {
			close(f.done)
			delete(q.flushes, f)
		}
	}
}

func (q *queuedMessages) startFlush() *flush {
	q.mu.Lock()
	defer q.mu.Unlock()
	f := &flush{last: q.last, remaining: q.count, done: make(chan struct{})}
	if f.remaining == 0 {
		close(f.done)

		return f
	}
	q.flushes[f] = struct{}{}

	return f
}

// endFlush returns the number of messages of the flush that still have no delivery report.
func (q *queuedMessages) endFlush(f *flush) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.flushes, f)

	return f.remaining
}

func (u untypedProducer) ProduceRaw(message *kafka.Message) error {
	message.TopicPartition.Topic = &u.topic
	message.TopicPartition.Partition = kafka.PartitionAny

	// The message is added before Produce, because its delivery report can arrive before Produce returns.
	sequence := u.queued.add()
	tracked := *message
	tracked.Opaque = queuedMessage{sequence: sequence, opaque: message.Opaque}
	if err := u.producer.Produce(&tracked, nil); err != nil {
		u.queued.remove(sequence)

		return fmt.Errorf("failed to queue the message for topic %s: %w", u.topic, err)
	}

	return nil
}

// FlushTimeout is the longest time that Flush waits.
const FlushTimeout = 3_000 * time.Millisecond

// Flush waits until each message that was queued before the call has its delivery report. It returns an error if
// some have none after FlushTimeout or when the producer is closed; the broker can still have written them.
func (u untypedProducer) Flush() error {
	waiting := u.queued.startFlush()
	// I just felt like 3000 because 3 second should be enough for messages to be flushed
	// we'll need to optimize this as we go
	timeout := time.NewTimer(FlushTimeout)
	defer timeout.Stop()
	closed := false
	select {
	case <-waiting.done:
	case <-u.served:
		closed = true
	case <-timeout.C:
	}
	remaining := u.queued.endFlush(waiting)
	if remaining == 0 {
		return nil
	}
	if closed {
		return fmt.Errorf("%d messages for topic %s had no delivery report when the producer closed", remaining, u.topic)
	}

	return fmt.Errorf("%d messages for topic %s had no delivery report after %s", remaining, u.topic, FlushTimeout)
}

// serveEvents passes each event of the client on to events, and takes out the message of each delivery report.
// It never waits for a reader of events, so the client can always hand over its delivery reports: an event that
// finds the buffer of events full is dropped.
func (u untypedProducer) serveEvents() {
	defer close(u.served)
	defer close(u.events)
	for event := range u.producer.Events() {
		sequence, isDeliveryReport := sequenceOf(event)
		select {
		case u.events <- event:
		default:
		}
		// The message is taken out after the event is passed on, so that Events holds the delivery report when
		// Flush returns.
		if isDeliveryReport {
			u.queued.remove(sequence)
		}
	}
}

// sequenceOf returns the sequence number of the message of a delivery report, and gives the report the Opaque of
// the caller back.
func sequenceOf(event kafka.Event) (uint64, bool) {
	report, ok := event.(*kafka.Message)
	if !ok {
		return 0, false
	}
	queued, ok := report.Opaque.(queuedMessage)
	if !ok {
		return 0, false
	}
	report.Opaque = queued.opaque

	return queued.sequence, true
}

func (u untypedProducer) Events() <-chan kafka.Event {
	return u.events
}

func (u untypedProducer) Close() {
	if u.producer.IsClosed() {
		return
	}
	u.Flush()
	u.producer.Close()
	<-u.served
}

func NewUntyped(topic string, cfg config.Kafka) (UntypedProducer, error) {
	eventsChannelSize := defaultEventsChannelSize
	if cfg.EventsChannelSize != nil {
		eventsChannelSize = *cfg.EventsChannelSize
	}
	if eventsChannelSize < 0 {
		return nil, fmt.Errorf("EventsChannelSize must be 0 or more, but it is %d", eventsChannelSize)
	}
	kafkaConfig := config.GetKafkaConfig(cfg)
	if err := kafkaConfig.SetKey("go.events.channel.size", clientEventsChannelSize); err != nil {
		return nil, fmt.Errorf("failed to set the events buffer of the client: %w", err)
	}
	p, err := kafka.NewProducer(kafkaConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create the producer for topic %s: %w", topic, err)
	}
	u := untypedProducer{
		producer: p,
		topic:    topic,
		queued:   &queuedMessages{flushes: map[*flush]struct{}{}},
		events:   make(chan kafka.Event, eventsChannelSize),
		served:   make(chan struct{}),
	}
	go u.serveEvents()

	return u, nil
}
