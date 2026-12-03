package producer

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/internal/schemaregistry"
)

// ErrClosed means that the producer closed before the delivery report came, so the outcome is unknown.
var ErrClosed = errors.New("the producer closed before the delivery report came")

type syncProducer[BodyType any] struct {
	schemaID int
	client   *kafka.Producer
	topic    string
	// closing lets Close wait for the calls that queue a message, because the client has no lock between its
	// Produce and its Close.
	closing   sync.RWMutex
	closed    chan struct{}
	closeOnce sync.Once
}

// NewSync returns a producer whose Produce waits for the delivery report of the message. Set
// config.Kafka.MessageTimeoutMs at least 2 seconds below the time that the ctx of Produce has left, so that the
// report, not ctx, decides the outcome.
func NewSync[MessageType any](topic string, cfg config.KPConfig) (SyncProducer[MessageType], error) {
	schemaID, err := schemaregistry.Publish[MessageType](topic, cfg.SchemaRegistryConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to register the message schema: %w", err)
	}

	kafkaConfig := config.GetKafkaConfig(cfg.KafkaConfig)
	if err := kafkaConfig.SetKey("go.events.channel.size", clientEventsChannelSize); err != nil {
		return nil, fmt.Errorf("failed to set the events buffer of the client: %w", err)
	}
	p, err := kafka.NewProducer(kafkaConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create the producer for topic %s: %w", topic, err)
	}
	// Nobody else reads these events, and the client sends no delivery report while their buffer is full.
	go func() {
		for range p.Events() {
		}
	}()

	return &syncProducer[MessageType]{
		schemaID: *schemaID,
		client:   p,
		topic:    topic,
		closed:   make(chan struct{}),
	}, nil
}

func (p *syncProducer[BodyType]) Produce(ctx context.Context, message BodyType) (kafka.TopicPartition, error) {
	if err := ctx.Err(); err != nil {
		return kafka.TopicPartition{}, fmt.Errorf("stopped before the message was queued: %w", err)
	}
	msg, err := newMessage(ctx, message, p.schemaID, p.topic)
	if err != nil {
		return kafka.TopicPartition{}, err
	}

	// Buffered, so that a report that comes after this call stopped waiting does not hold up later reports.
	delivery := make(chan kafka.Event, 1)
	if err := p.queue(msg, delivery); err != nil {
		return kafka.TopicPartition{}, fmt.Errorf("failed to queue the message for topic %s: %w", p.topic, err)
	}

	select {
	case event := <-delivery:
		return deliveryResult(event)
	case <-ctx.Done():
		err = fmt.Errorf("stopped waiting for the delivery report: %w", ctx.Err())
	case <-p.closed:
		err = ErrClosed
	}
	// A report that came at the same time as the end of the wait still decides the outcome.
	select {
	case event := <-delivery:
		return deliveryResult(event)
	default:
		return kafka.TopicPartition{}, err
	}
}

func (p *syncProducer[BodyType]) queue(msg *kafka.Message, delivery chan kafka.Event) error {
	p.closing.RLock()
	defer p.closing.RUnlock()
	select {
	case <-p.closed:
		return errors.New("the producer is closed")
	default:
	}
	if err := p.client.Produce(msg, delivery); err != nil {
		return fmt.Errorf("the client refused the message: %w", err)
	}

	return nil
}

func deliveryResult(event kafka.Event) (kafka.TopicPartition, error) {
	report, ok := event.(*kafka.Message)
	if !ok {
		return kafka.TopicPartition{}, fmt.Errorf("received a delivery event of type %T", event)
	}
	if report.TopicPartition.Error != nil {
		return report.TopicPartition, fmt.Errorf("failed to deliver the message: %w", report.TopicPartition.Error)
	}

	return report.TopicPartition, nil
}

// Close lets the queued messages finish for up to FlushTimeout, then makes the calls that still wait return ErrClosed.
func (p *syncProducer[BodyType]) Close() {
	p.closeOnce.Do(func() {
		p.client.Flush(int(FlushTimeout.Milliseconds()))
		p.closing.Lock()
		defer p.closing.Unlock()
		close(p.closed)
		p.client.Close()
	})
}
