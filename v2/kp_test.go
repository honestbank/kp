//go:build !race

package v2_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"

	v2 "github.com/honestbank/kp/v2"
	"github.com/honestbank/kp/v2/config"
	consumer2 "github.com/honestbank/kp/v2/consumer"
	"github.com/honestbank/kp/v2/middlewares/consumer"
	"github.com/honestbank/kp/v2/middlewares/deadletter"
	"github.com/honestbank/kp/v2/middlewares/retry"
	"github.com/honestbank/kp/v2/producer"
)

type MyType struct {
	Count    int
	Username string
}

type MyMw struct {
}

func (m MyMw) Process(ctx context.Context, item *kafka.Message, next func(ctx context.Context, item *kafka.Message) error) error {
	fmt.Println("Before:")
	result := next(ctx, item)
	fmt.Printf("After with return value: %v\n", result)

	return result
}

func handleDelivery(ctx context.Context, deliveryChan <-chan kafka.Event) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-deliveryChan:
			switch ev := e.(type) {
			case kafka.Error:
				fmt.Println("Kafka error:", ev)
			case *kafka.Message:
				tp := ev.TopicPartition
				if ev.TopicPartition.Error != nil {
					fmt.Println("Kafka message delivery failed:", tp)
				}
				if ev.TopicPartition.Error == nil {
					fmt.Println("Kafka message delivered:", tp)
				}
			default:
				fmt.Println("Unknown delivery event:", e)
			}
		}
	}
}

func TestKP(t *testing.T) {
	kafkaCfg := config.Kafka{BootstrapServers: "localhost", ConsumerGroupName: "integration-tests"}
	schemaRegistryConfig := config.SchemaRegistry{Endpoint: "http://localhost:8082"}
	c, err := kafka.NewAdminClient(config.GetKafkaConfig(config.Kafka{BootstrapServers: "localhost"}))
	assert.NoError(t, err)
	_, err = c.CreateTopics(context.Background(), []kafka.TopicSpecification{{Topic: "kp-topic", ReplicationFactor: 1, NumPartitions: 1}, {Topic: "kp-topic-retry", ReplicationFactor: 1, NumPartitions: 1}, {Topic: "kp-topic-dlt", ReplicationFactor: 1, NumPartitions: 1}})
	assert.NoError(t, err)

	p, err := producer.New[MyType]("kp-topic", config.KPConfig{KafkaConfig: kafkaCfg, SchemaRegistryConfig: schemaRegistryConfig})
	assert.NoError(t, err)
	go func() {
		handleDelivery(context.Background(), p.Events())
	}()

	kp := v2.New[kafka.Message]()
	messageProcessCount := 0
	const retryCount = 10
	retryTopicProducer, err := producer.New[UserLoggedInEvent]("kp-topic-retry", config.KPConfig{KafkaConfig: kafkaCfg, SchemaRegistryConfig: schemaRegistryConfig})
	if err != nil {
		panic(err)
	}
	go func() {
		handleDelivery(context.Background(), retryTopicProducer.Events())
	}()
	dltProducer, err := producer.New[UserLoggedInEvent]("kp-topic-dlt", config.KPConfig{KafkaConfig: kafkaCfg, SchemaRegistryConfig: schemaRegistryConfig})
	if err != nil {
		panic(err)
	}
	go func() {
		handleDelivery(context.Background(), dltProducer.Events())
	}()

	p.Produce(context.Background(), MyType{Username: "username1", Count: 1})
	p.Flush()

	kafkaConsumer, err := consumer2.New([]string{"kp-topic", "kp-topic-retry"}, kafkaCfg.WithDefaults())
	if err != nil {
		panic(err)
	}
	defer kafkaConsumer.Close()

	go func() {
		time.Sleep(time.Second * (retryCount / 2))
		kp.Stop()
	}()
	err = kp.AddMiddleware(consumer.NewConsumerMiddleware(kafkaConsumer)).
		AddMiddleware(MyMw{}).
		AddMiddleware(retry.NewRetryMiddleware(retryTopicProducer, func(err error) {})).
		AddMiddleware(deadletter.NewDeadletterMiddleware(dltProducer, retryCount, func(err error) {})).
		Run(func(ctx context.Context, message *kafka.Message) error {
			fmt.Printf("%v\n", message)
			messageProcessCount++

			return errors.New("some error")
		})
	assert.Equal(t, retryCount+1, messageProcessCount)
	assert.NoError(t, err)
}

type flushRecorder struct {
	flushes int
	err     error
}

func (f *flushRecorder) ProduceRaw(*kafka.Message) error { return nil }

func (f *flushRecorder) Flush() error {
	f.flushes++

	return f.err
}

func runOnce(processor v2.MessageProcessor[kafka.Message]) error {
	return processor.Run(func(ctx context.Context, item *kafka.Message) error {
		processor.Stop()

		return nil
	})
}

func TestRunClosesTheChain(t *testing.T) {
	t.Run("flushes the retry and dead-letter producers when it stops", func(t *testing.T) {
		retryProducer := &flushRecorder{}
		deadletterProducer := &flushRecorder{}
		processor := v2.New[kafka.Message]()
		processor.AddMiddleware(retry.NewRetryMiddleware(retryProducer, func(error) {}))
		processor.AddMiddleware(deadletter.NewBuilder().Build(deadletterProducer, 3))

		err := runOnce(processor)

		assert.NoError(t, err)
		assert.Equal(t, 1, retryProducer.flushes)
		assert.Equal(t, 1, deadletterProducer.flushes)
	})

	t.Run("returns the error of a flush that left messages queued", func(t *testing.T) {
		errQueued := errors.New("1 messages were still queued")
		processor := v2.New[kafka.Message]()
		processor.AddMiddleware(retry.NewRetryMiddleware(&flushRecorder{err: errQueued}, func(error) {}))

		err := runOnce(processor)

		assert.ErrorIs(t, err, errQueued)
	})
}
