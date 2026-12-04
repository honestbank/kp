package producer

import (
	"fmt"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"

	"github.com/honestbank/kp/v2/config"
)

type untypedProducer struct {
	producer *kafka.Producer
	topic    string
}

func (u untypedProducer) ProduceRaw(message *kafka.Message) error {
	message.TopicPartition.Topic = &u.topic
	message.TopicPartition.Partition = kafka.PartitionAny

	return u.producer.Produce(message, nil)
}

// I just felt like 3000 because 3 second should be enough for messages to be flushed
// we'll need to optimize this as we go
const flushTimeout = 3_000 * time.Millisecond

const flushPollInterval = 10 * time.Millisecond

func (u untypedProducer) Flush() error {
	if u.producer.IsClosed() {
		return nil
	}
	deadline := time.Now().Add(flushTimeout)
	for {
		queued := u.queued()
		if queued <= 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d messages for topic %s were still queued after %s", queued, u.topic, flushTimeout)
		}
		time.Sleep(flushPollInterval)
	}
}

// queued counts the messages that librdkafka still holds. Len also counts the unread events of Events, which
// stay until the caller reads them.
func (u untypedProducer) queued() int {
	// Read before Len, so that an event that arrives in between raises the count instead of hiding a queued message.
	unread := len(u.producer.Events())

	return u.producer.Len() - unread
}

func (u untypedProducer) Events() <-chan kafka.Event {
	return u.producer.Events()
}

func (u untypedProducer) Close() {
	if u.producer.IsClosed() {
		return
	}
	u.Flush()
	u.producer.Close()
}

func NewUntyped(topic string, cfg config.Kafka) (UntypedProducer, error) {
	p, err := kafka.NewProducer(config.GetKafkaConfig(cfg))
	if err != nil {
		return nil, err
	}
	return untypedProducer{
		producer: p,
		topic:    topic,
	}, nil
}
