package producer_test

import (
	"testing"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/producer"
)

const flushTopic = "flush-topic"

func newFlushProducer(t *testing.T) (producer.UntypedProducer, *kafka.MockCluster) {
	t.Helper()
	cluster, err := kafka.NewMockCluster(1)
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	require.NoError(t, cluster.CreateTopic(flushTopic, 1, 1))

	p, err := producer.NewUntyped(flushTopic, config.Kafka{BootstrapServers: cluster.BootstrapServers()})
	require.NoError(t, err)
	t.Cleanup(p.Close)

	return p, cluster
}

func TestUntypedProducer_Flush(t *testing.T) {
	t.Run("returns at once when only unread delivery reports remain", func(t *testing.T) {
		p, _ := newFlushProducer(t)
		for range 5 {
			require.NoError(t, p.ProduceRaw(&kafka.Message{Value: []byte("message")}))
		}
		require.NoError(t, p.Flush())
		require.Eventually(t, func() bool { return len(p.Events()) == 5 }, 5*time.Second, 10*time.Millisecond)

		start := time.Now()
		err := p.Flush()

		assert.NoError(t, err)
		assert.Less(t, time.Since(start), time.Second, "the unread reports in Events do not hold up Flush")
	})

	t.Run("returns an error when messages stay queued", func(t *testing.T) {
		p, cluster := newFlushProducer(t)
		require.NoError(t, cluster.SetBrokerDown(1))
		require.NoError(t, p.ProduceRaw(&kafka.Message{Value: []byte("message")}))

		err := p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic "+flushTopic+" were still queued")
	})

	t.Run("returns at once for a closed producer", func(t *testing.T) {
		p, _ := newFlushProducer(t)
		p.Close()

		start := time.Now()
		err := p.Flush()

		assert.NoError(t, err)
		assert.Less(t, time.Since(start), time.Second)
	})
}
