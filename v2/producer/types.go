package producer

import (
	"context"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
)

type Producer[BodyType any] interface {
	Close()
	Events() <-chan kafka.Event
	Flush() error
	Produce(context context.Context, message BodyType) error
	ProduceRaw(message *kafka.Message) error
}

// SyncProducer sends a message and waits for its delivery report.
type SyncProducer[BodyType any] interface {
	// Close lets the queued messages finish for up to FlushTimeout, then makes the calls that still wait return
	// ErrClosed. After Close, Produce returns an error.
	Close()
	// Produce returns where the broker wrote the message. With a delivery error it also returns the topic and the
	// partition of the message. After an error, the broker can still have the message.
	Produce(ctx context.Context, message BodyType) (kafka.TopicPartition, error)
}

type UntypedProducer interface {
	Close()
	Events() <-chan kafka.Event
	Flush() error
	ProduceRaw(message *kafka.Message) error
}
