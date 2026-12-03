package producer

import (
	"context"
	"fmt"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/internal/schemaregistry"
	"github.com/honestbank/kp/v2/internal/serialization"
	"github.com/honestbank/kp/v2/internal/tracing"
)

type contextKey string

// MessageKey can be used for passing keys before [this](https://github.com/honestbank/kp/issues/81) gets implemented.
const MessageKey contextKey = "messageKey"

type producer[BodyType any] struct {
	schemaID int
	k        UntypedProducer
	topic    string
}

func (p producer[BodyType]) Produce(ctx context.Context, message BodyType) error {
	msg, err := newMessage(ctx, message, p.schemaID, p.topic)
	if err != nil {
		return err
	}

	return p.k.ProduceRaw(msg)
}

func newMessage(ctx context.Context, message any, schemaID int, topic string) (*kafka.Message, error) {
	value, err := serialization.Encode(message, schemaID)
	if err != nil {
		return nil, fmt.Errorf("failed to encode the message: %w", err)
	}

	partition := kafka.TopicPartition{
		Topic:     &topic,
		Partition: kafka.PartitionAny,
	}
	msg := &kafka.Message{
		TopicPartition: partition,
		Value:          value,
	}
	if val := ctx.Value(MessageKey); val != nil {
		msg.Key = val.([]byte)
	}
	tracing.InjectTraceHeaders(ctx, msg)

	return msg, nil
}

func (p producer[BodyType]) Flush() error {
	if err := p.k.Flush(); err != nil {
		return fmt.Errorf("failed to flush the producer: %w", err)
	}

	return nil
}

func (p producer[BodyType]) Events() <-chan kafka.Event {
	return p.k.Events()
}

func (p producer[BodyType]) Close() {
	p.k.Close()
}

func (p producer[BodyType]) ProduceRaw(message *kafka.Message) error {
	return p.k.ProduceRaw(message)
}

func New[MessageType any](topic string, cfg config.KPConfig) (Producer[MessageType], error) {
	schemaID, err := schemaregistry.Publish[MessageType](topic, cfg.SchemaRegistryConfig)
	if err != nil {
		return nil, err
	}

	k, err := NewUntyped(topic, cfg.KafkaConfig)
	if err != nil {
		return nil, err
	}

	return producer[MessageType]{
		k:        k,
		schemaID: *schemaID,
		topic:    topic,
	}, nil
}
