package producer_test

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/internal/serialization"
	"github.com/honestbank/kp/v2/producer"
)

const syncTopic = "sync-topic"

type syncMessage struct {
	ID string `avro:"id"`
}

func newSyncProducer(t *testing.T, kafkaConfig config.Kafka) (producer.SyncProducer[syncMessage], *kafka.MockCluster) {
	t.Helper()
	cluster, err := kafka.NewMockCluster(1)
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	require.NoError(t, cluster.CreateTopic(syncTopic, 1, 1))

	kafkaConfig.BootstrapServers = cluster.BootstrapServers()
	p, err := producer.NewSync[syncMessage](syncTopic, config.KPConfig{
		KafkaConfig:          kafkaConfig.WithDefaults(),
		SchemaRegistryConfig: config.SchemaRegistry{Endpoint: "mock://kp"},
	})
	require.NoError(t, err)
	t.Cleanup(p.Close)

	return p, cluster
}

func newRecordReader(t *testing.T, cluster *kafka.MockCluster) *kafka.Consumer {
	t.Helper()
	c, err := kafka.NewConsumer(&kafka.ConfigMap{"bootstrap.servers": cluster.BootstrapServers(), "group.id": "sync-test"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	topic := syncTopic
	require.NoError(t, c.Assign([]kafka.TopicPartition{{Topic: &topic, Partition: 0, Offset: kafka.OffsetBeginning}}))

	return c
}

func readID(t *testing.T, reader *kafka.Consumer) string {
	t.Helper()
	record, err := reader.ReadMessage(10 * time.Second)
	require.NoError(t, err)
	value, err := serialization.Decode[syncMessage](record.Value)
	require.NoError(t, err)

	return value.ID
}

func TestSyncProducer_Produce(t *testing.T) {
	t.Run("returns where the broker wrote the message", func(t *testing.T) {
		p, _ := newSyncProducer(t, config.Kafka{})

		written, err := p.Produce(t.Context(), syncMessage{ID: "1"})

		require.NoError(t, err)
		assert.Equal(t, syncTopic, *written.Topic)
		assert.Equal(t, int32(0), written.Partition)
		assert.Equal(t, kafka.Offset(0), written.Offset)
	})

	t.Run("writes the key from ctx and the Avro value of the message", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		ctx := context.WithValue(t.Context(), producer.MessageKey, []byte("key-1"))

		_, err := p.Produce(ctx, syncMessage{ID: "1"})

		require.NoError(t, err)
		record, err := newRecordReader(t, cluster).ReadMessage(10 * time.Second)
		require.NoError(t, err)
		assert.Equal(t, []byte("key-1"), record.Key)
		value, err := serialization.Decode[syncMessage](record.Value)
		require.NoError(t, err)
		assert.Equal(t, syncMessage{ID: "1"}, *value)
	})

	t.Run("returns the delivery error when librdkafka gives up after MessageTimeoutMs", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{MessageTimeoutMs: new(100)})
		require.NoError(t, cluster.SetBrokerDown(1))
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		_, err := p.Produce(ctx, syncMessage{ID: "1"})

		kafkaErr, ok := errors.AsType[kafka.Error](err)
		require.True(t, ok, "got %v", err)
		assert.Equal(t, kafka.ErrMsgTimedOut, kafkaErr.Code())
	})

	t.Run("returns ctx's error when the delivery report does not come in time", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		require.NoError(t, cluster.SetBrokerDown(1))
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()

		_, err := p.Produce(ctx, syncMessage{ID: "1"})

		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("does not queue the message when ctx has already ended", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := p.Produce(ctx, syncMessage{ID: "1"})

		require.ErrorIs(t, err, context.Canceled)
		_, err = newRecordReader(t, cluster).ReadMessage(2 * time.Second)
		kafkaErr, ok := errors.AsType[kafka.Error](err)
		require.True(t, ok, "got %v", err)
		assert.True(t, kafkaErr.IsTimeout(), "the topic has a record")
	})

	t.Run("a report that comes after an earlier wait ended does not hold up the next report", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		require.NoError(t, cluster.SetBrokerDown(1))
		shortCtx, cancelShort := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancelShort()
		_, err := p.Produce(shortCtx, syncMessage{ID: "1"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NoError(t, cluster.SetBrokerUp(1))
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()

		_, err = p.Produce(ctx, syncMessage{ID: "2"})

		require.NoError(t, err)
		reader := newRecordReader(t, cluster)
		assert.Equal(t, "1", readID(t, reader), "the message whose wait ended is still written")
		assert.Equal(t, "2", readID(t, reader))
	})

	t.Run("Close makes a call that still waits return ErrClosed", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		require.NoError(t, cluster.SetBrokerDown(1))
		result := make(chan error, 1)
		go func() {
			_, err := p.Produce(t.Context(), syncMessage{ID: "1"})
			result <- err
		}()
		time.Sleep(200 * time.Millisecond)

		p.Close()

		select {
		case err := <-result:
			assert.ErrorIs(t, err, producer.ErrClosed)
		case <-time.After(10 * time.Second):
			t.Fatal("Produce did not return after Close")
		}
	})
}

func TestSyncProducer_Close(t *testing.T) {
	t.Run("can be called twice", func(t *testing.T) {
		p, _ := newSyncProducer(t, config.Kafka{})

		assert.NotPanics(t, func() {
			p.Close()
			p.Close()
		})
	})

	t.Run("returns quickly when no call waits", func(t *testing.T) {
		p, _ := newSyncProducer(t, config.Kafka{})
		_, err := p.Produce(t.Context(), syncMessage{ID: "1"})
		require.NoError(t, err)

		start := time.Now()
		p.Close()

		assert.Less(t, time.Since(start), producer.FlushTimeout/2)
	})

	t.Run("ends the goroutine that drains the events of the client", func(t *testing.T) {
		p, _ := newSyncProducer(t, config.Kafka{})
		drainRuns := func() bool {
			buf := make([]byte, 1<<20)

			return strings.Contains(string(buf[:runtime.Stack(buf, true)]), "producer.NewSync")
		}
		require.True(t, drainRuns(), "the test does not find the drain goroutine")

		p.Close()

		assert.Eventually(t, func() bool { return !drainRuns() }, 5*time.Second, 50*time.Millisecond, "the drain goroutine still runs")
	})

	t.Run("makes Produce refuse a message after it", func(t *testing.T) {
		p, _ := newSyncProducer(t, config.Kafka{})
		p.Close()

		_, err := p.Produce(t.Context(), syncMessage{ID: "1"})

		require.ErrorContains(t, err, "the producer is closed")
		assert.NotErrorIs(t, err, producer.ErrClosed)
	})

	t.Run("answers each call that runs while it closes", func(t *testing.T) {
		p, _ := newSyncProducer(t, config.Kafka{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				for {
					_, err := p.Produce(t.Context(), syncMessage{ID: "1"})
					if err == nil {
						continue
					}
					if !errors.Is(err, producer.ErrClosed) {
						assert.ErrorContains(t, err, "the producer is closed")
					}

					return
				}
			})
		}
		time.Sleep(100 * time.Millisecond)

		p.Close()

		wg.Wait()
	})

	t.Run("lets a queued message finish when the broker comes back during the flush", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		require.NoError(t, cluster.SetBrokerDown(1))
		result := make(chan error, 1)
		go func() {
			_, err := p.Produce(t.Context(), syncMessage{ID: "1"})
			result <- err
		}()
		time.Sleep(200 * time.Millisecond)
		time.AfterFunc(200*time.Millisecond, func() { _ = cluster.SetBrokerUp(1) })

		p.Close()

		assert.NoError(t, <-result)
		assert.Equal(t, "1", readID(t, newRecordReader(t, cluster)))
	})
}

func TestSyncProducer_ProduceConcurrently(t *testing.T) {
	t.Run("gives each call the report of its own message", func(t *testing.T) {
		p, cluster := newSyncProducer(t, config.Kafka{})
		const calls = 50
		offsets := make([]kafka.Offset, calls)
		errs := make([]error, calls)
		var wg sync.WaitGroup
		for i := range calls {
			wg.Go(func() {
				written, err := p.Produce(t.Context(), syncMessage{ID: string(rune('A' + i))})
				errs[i] = err
				offsets[i] = written.Offset
			})
		}
		wg.Wait()

		seen := map[kafka.Offset]bool{}
		for i := range calls {
			require.NoError(t, errs[i])
			seen[offsets[i]] = true
		}
		assert.Len(t, seen, calls, "two calls got the report of the same message")
		reader := newRecordReader(t, cluster)
		ids := map[string]bool{}
		for range calls {
			ids[readID(t, reader)] = true
		}
		assert.Len(t, ids, calls)
	})

	t.Run("a second producer on the same cluster is independent", func(t *testing.T) {
		first, cluster := newSyncProducer(t, config.Kafka{})
		second, err := producer.NewSync[syncMessage](syncTopic, config.KPConfig{
			KafkaConfig:          config.Kafka{BootstrapServers: cluster.BootstrapServers()}.WithDefaults(),
			SchemaRegistryConfig: config.SchemaRegistry{Endpoint: "mock://kp"},
		})
		require.NoError(t, err)
		t.Cleanup(second.Close)

		first.Close()
		written, err := second.Produce(t.Context(), syncMessage{ID: "2"})

		require.NoError(t, err)
		assert.Equal(t, kafka.Offset(0), written.Offset)
	})
}
