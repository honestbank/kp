//go:build integration_test

package producer_test

import (
	"context"
	"encoding/binary"
	"strconv"
	"testing"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/confluentinc/confluent-kafka-go/v2/schemaregistry"
	"github.com/confluentinc/confluent-kafka-go/v2/schemaregistry/serde"
	"github.com/confluentinc/confluent-kafka-go/v2/schemaregistry/serde/avro"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/internal/serialization"
	"github.com/honestbank/kp/v2/producer"
)

type MyMessage struct {
	Id    string `json:"id" avro:"id"`
	Count int    `json:"count" avro:"count"`
}

type MyMessageBreaking struct {
	Id     string `json:"id" avro:"id"`
	Count2 int    `json:"count2" avro:"count2"`
}

func TestNewProducer(t *testing.T) {
	cfg := config.KPConfig{
		KafkaConfig:          config.Kafka{BootstrapServers: "localhost"}.WithDefaults(),
		SchemaRegistryConfig: config.SchemaRegistry{Endpoint: "http://localhost:8082"},
	}
	t.Run("schema registry", func(t *testing.T) {
		t.Run("when a producer is initialized, schema is automatically registered", func(t *testing.T) {
			_, err := producer.New[MyMessage]("test-topic-3", cfg)
			assert.NoError(t, err)
			client, err := schemaregistry.NewClient(schemaregistry.NewConfigWithAuthentication(
				"http://localhost:8082",
				"",
				"",
			))
			assert.NoError(t, err)
			res, err := client.GetLatestSchemaMetadata("test-topic-3-value")
			assert.NoError(t, err)
			assert.Equal(t, "test-topic-3-value", res.Subject)
		})
		t.Run("fails initializing producer if there's a breaking change in schema", func(t *testing.T) {
			_, err := producer.New[MyMessage]("test-topic-1", cfg)
			_, err = producer.New[MyMessageBreaking]("test-topic-1", cfg)
			assert.Error(t, err)
		})
		t.Run("non breaking change allows initialization", func(t *testing.T) {
			_, err := producer.New[MyMessage]("test-topic-2", cfg)
			_, err = producer.New[MyMessage]("test-topic-2", cfg)
			assert.NoError(t, err)
		})
	})
}

func TestNew(t *testing.T) {
	cfg := config.KPConfig{
		KafkaConfig:          config.Kafka{BootstrapServers: "localhost"}.WithDefaults(),
		SchemaRegistryConfig: config.SchemaRegistry{Endpoint: "http://localhost:8082"},
	}
	t.Run("produce through confluent", func(t *testing.T) {
		confluentProducer, err := kafka.NewProducer(&kafka.ConfigMap{"bootstrap.servers": "localhost"})
		assert.NoError(t, err)
		client, err := schemaregistry.NewClient(schemaregistry.NewConfig("http://localhost:8082"))
		assert.NoError(t, err)
		ser, err := avro.NewGenericSerializer(client, serde.ValueSerde, avro.NewSerializerConfig())
		assert.NoError(t, err)
		topic := "topic-confluent"
		defer confluentProducer.Flush(3000)

		for i := 0; i < 250; i++ {
			payload, err := ser.Serialize(topic, &BenchmarkMessage{
				Body:  "hello-world",
				Count: i,
			})
			assert.NoError(t, err)
			// do a hack to get schema id
			// schemaID := payload[1:5]
			schemaID := int(binary.BigEndian.Uint32(payload[1:5]))
			kPayload, err := serialization.Encode(BenchmarkMessage{
				Body:  "hello-world",
				Count: i,
			}, schemaID)
			assert.Equal(t, kPayload, payload)
			assert.Equal(t, len(kPayload), len(payload))
			err = confluentProducer.Produce(&kafka.Message{
				TopicPartition: kafka.TopicPartition{Topic: &topic, Partition: kafka.PartitionAny},
				Value:          payload,
			}, nil)
			assert.NoError(t, err)
		}
	})
	t.Run("produce through kp", func(t *testing.T) {
		kp, err := producer.New[BenchmarkMessage]("topic-kp", cfg)
		assert.NoError(t, err)
		defer kp.Flush()

		for i := 0; i < 25000; i++ {
			err := kp.Produce(context.Background(), BenchmarkMessage{
				Body:  "hello-world",
				Count: i,
			})
			assert.NoError(t, err)
		}
	})
	t.Run("close delivers what the producer holds, then ends its events", func(t *testing.T) {
		kp, err := producer.New[BenchmarkMessage]("topic-kp", cfg)
		assert.NoError(t, err)
		assert.NoError(t, kp.Produce(context.Background(), BenchmarkMessage{Body: "hello-world"}))

		kp.Close()

		delivered := 0
		for event := range kp.Events() {
			if message, ok := event.(*kafka.Message); ok && message.TopicPartition.Error == nil {
				delivered++
			}
		}
		assert.Equal(t, 1, delivered)
	})
	t.Run("produce through kp with keys", func(t *testing.T) {
		kp, err := producer.New[BenchmarkMessage]("topic-kp", cfg)
		assert.NoError(t, err)
		defer kp.Flush()

		for i := 0; i < 25000; i++ {
			err := kp.Produce(context.WithValue(context.Background(), producer.MessageKey, []byte(strconv.Itoa(i))), BenchmarkMessage{
				Body:  "hello-world",
				Count: i,
			})
			assert.NoError(t, err)
		}
	})
}

func TestNewUntyped(t *testing.T) {
	t.Run("close delivers what the producer holds, then ends its events", func(t *testing.T) {
		p, err := producer.NewUntyped("topic-kp", config.Kafka{BootstrapServers: "localhost"}.WithDefaults())
		assert.NoError(t, err)
		assert.NoError(t, p.ProduceRaw(&kafka.Message{Value: []byte("hello-world")}))

		p.Close()
		p.Close()

		delivered := 0
		for event := range p.Events() {
			if message, ok := event.(*kafka.Message); ok && message.TopicPartition.Error == nil {
				delivered++
			}
		}
		assert.Equal(t, 1, delivered)
	})
}

func TestProducer_Flush(t *testing.T) {
	t.Run("returns the error of the flush when messages stay queued", func(t *testing.T) {
		cluster, err := kafka.NewMockCluster(1)
		require.NoError(t, err)
		t.Cleanup(cluster.Close)
		p, err := producer.New[MyMessage]("flush-error-topic", config.KPConfig{
			KafkaConfig:          config.Kafka{BootstrapServers: cluster.BootstrapServers()},
			SchemaRegistryConfig: config.SchemaRegistry{Endpoint: "mock://"},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = cluster.SetBrokerUp(1)
			p.Close()
		})
		require.NoError(t, cluster.SetBrokerDown(1))
		require.NoError(t, p.Produce(t.Context(), MyMessage{}))

		err = p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic flush-error-topic had no delivery report after")
	})
}
