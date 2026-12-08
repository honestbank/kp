package producer_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/producer"
)

const untypedTopic = "untyped-topic"

// newUntypedProducer returns a producer on a mock cluster of one broker. A nil eventsChannelSize keeps the default.
func newUntypedProducer(t *testing.T, eventsChannelSize *int) (producer.UntypedProducer, *kafka.MockCluster) {
	t.Helper()
	cluster, err := kafka.NewMockCluster(1)
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	require.NoError(t, cluster.CreateTopic(untypedTopic, 1, 1))

	p, err := producer.NewUntyped(untypedTopic, config.Kafka{BootstrapServers: cluster.BootstrapServers(), EventsChannelSize: eventsChannelSize})
	require.NoError(t, err)
	t.Cleanup(func() {
		// With the broker up, Close does not wait its flush timeout for a message of a test that took the broker down.
		_ = cluster.SetBrokerUp(1)
		p.Close()
	})

	return p, cluster
}

// newUntypedProducerOnTwoBrokers returns a producer on a mock cluster of two brokers that each lead one partition
// of the topic. It also returns a message key for the partition of each broker.
func newUntypedProducerOnTwoBrokers(t *testing.T) (p producer.UntypedProducer, cluster *kafka.MockCluster, keyOfBroker1, keyOfBroker2 []byte) {
	t.Helper()
	cluster, err := kafka.NewMockCluster(2)
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	require.NoError(t, cluster.CreateTopic(untypedTopic, 2, 1))
	p, err = producer.NewUntyped(untypedTopic, config.Kafka{BootstrapServers: cluster.BootstrapServers()})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = cluster.SetBrokerUp(2)
		p.Close()
	})

	admin, err := kafka.NewAdminClient(&kafka.ConfigMap{"bootstrap.servers": cluster.BootstrapServers()})
	require.NoError(t, err)
	defer admin.Close()
	metadata, err := admin.GetMetadata(new(untypedTopic), false, 10_000)
	require.NoError(t, err)
	brokerOfPartition := map[int32]int32{}
	for _, partition := range metadata.Topics[untypedTopic].Partitions {
		brokerOfPartition[partition.ID] = partition.Leader
	}
	require.Len(t, brokerOfPartition, 2)
	keyOfBroker := map[int32][]byte{}
	for i := range 100 {
		if keyOfBroker[1] != nil && keyOfBroker[2] != nil {
			break
		}
		key := []byte(strconv.Itoa(i))
		require.NoError(t, p.ProduceRaw(&kafka.Message{Key: key}))
		keyOfBroker[brokerOfPartition[nextDeliveryReport(t, p).TopicPartition.Partition]] = key
	}
	require.NotNil(t, keyOfBroker[1], "broker 1 must lead a partition")
	require.NotNil(t, keyOfBroker[2], "broker 2 must lead a partition")

	return p, cluster, keyOfBroker[1], keyOfBroker[2]
}

func produceMessages(t *testing.T, p producer.UntypedProducer, count int) {
	t.Helper()
	for range count {
		require.NoError(t, p.ProduceRaw(&kafka.Message{Value: []byte("message")}))
	}
}

// nextDeliveryReport reads Events until a delivery report comes. Events also has the errors of the client.
func nextDeliveryReport(t *testing.T, p producer.UntypedProducer) *kafka.Message {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event := <-p.Events():
			if report, ok := event.(*kafka.Message); ok {
				return report
			}
		case <-timeout:
			require.Fail(t, "no delivery report arrived")
		}
	}
}

// heldDeliveryReports takes the events that Events of an open producer holds now, and returns the delivery reports.
func heldDeliveryReports(p producer.UntypedProducer) []*kafka.Message {
	var reports []*kafka.Message
	for {
		select {
		case event := <-p.Events():
			if report, ok := event.(*kafka.Message); ok {
				reports = append(reports, report)
			}
		default:
			return reports
		}
	}
}

func TestUntypedProducer_Flush(t *testing.T) {
	t.Run("returns when each message has its delivery report, which Events then holds", func(t *testing.T) {
		p, _ := newUntypedProducer(t, nil)
		produceMessages(t, p, 5)
		start := time.Now()

		err := p.Flush()

		assert.NoError(t, err)
		assert.Less(t, time.Since(start), producer.FlushTimeout)
		assert.Len(t, heldDeliveryReports(p), 5)
	})

	t.Run("returns an error when messages stay queued", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, nil)
		require.NoError(t, cluster.SetBrokerDown(1))
		produceMessages(t, p, 1)

		err := p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic "+untypedTopic+" had no delivery report after "+producer.FlushTimeout.String())
	})

	t.Run("leaves a message queued after the timeout, and the producer delivers it when the broker is back", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, nil)
		require.NoError(t, cluster.SetBrokerDown(1))
		produceMessages(t, p, 1)
		require.Error(t, p.Flush())
		require.NoError(t, cluster.SetBrokerUp(1))

		require.Eventually(t, func() bool { return p.Flush() == nil }, 30*time.Second, 10*time.Millisecond)

		assert.NoError(t, nextDeliveryReport(t, p).TopicPartition.Error)
	})

	t.Run("counts a queued message while a reader takes older delivery reports from Events", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, nil)
		produceMessages(t, p, 3)
		require.NoError(t, p.Flush())
		require.NoError(t, cluster.SetBrokerDown(1))
		produceMessages(t, p, 1)
		go func() {
			for range p.Events() {
			}
		}()

		err := p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic "+untypedTopic+" had no delivery report after")
	})

	t.Run("waits for a message that was queued before it, while later messages are delivered", func(t *testing.T) {
		p, cluster, keyOfBroker1, keyOfBroker2 := newUntypedProducerOnTwoBrokers(t)
		require.NoError(t, cluster.SetBrokerDown(2))
		require.NoError(t, p.ProduceRaw(&kafka.Message{Key: keyOfBroker2}))
		flushed := make(chan error, 1)
		go func() { flushed <- p.Flush() }()

		for range 5 {
			require.NoError(t, p.ProduceRaw(&kafka.Message{Key: keyOfBroker1}))
			require.NoError(t, nextDeliveryReport(t, p).TopicPartition.Error)
		}

		assert.ErrorContains(t, <-flushed, "1 messages for topic "+untypedTopic+" had no delivery report after")
	})

	t.Run("does not wait for a message that is queued after it started", func(t *testing.T) {
		p, cluster, keyOfBroker1, keyOfBroker2 := newUntypedProducerOnTwoBrokers(t)
		require.NoError(t, cluster.SetBrokerDown(2))
		// Broker 1 answers late, so the flush still waits when the next message is queued.
		require.NoError(t, cluster.SetRoundtripDuration(1, 2*producer.FlushTimeout/3))
		require.NoError(t, p.ProduceRaw(&kafka.Message{Key: keyOfBroker1}))
		flushed := make(chan error, 1)
		go func() { flushed <- p.Flush() }()
		time.Sleep(producer.FlushTimeout / 3)

		require.NoError(t, p.ProduceRaw(&kafka.Message{Key: keyOfBroker2}))

		assert.NoError(t, <-flushed)
	})

	t.Run("does not wait for a reader when the buffer of Events is full", func(t *testing.T) {
		p, _ := newUntypedProducer(t, new(1))
		produceMessages(t, p, 5)
		start := time.Now()

		err := p.Flush()

		assert.NoError(t, err)
		assert.Less(t, time.Since(start), producer.FlushTimeout)
		assert.Len(t, p.Events(), 1)
	})

	t.Run("does not count a message that the client refused", func(t *testing.T) {
		p, _ := newUntypedProducer(t, nil)
		tooLarge := make([]byte, 2_000_000)
		err := p.ProduceRaw(&kafka.Message{Value: tooLarge})
		kafkaErr, ok := errors.AsType[kafka.Error](err)
		require.True(t, ok)
		require.Equal(t, kafka.ErrMsgSizeTooLarge, kafkaErr.Code())
		start := time.Now()

		err = p.Flush()

		assert.NoError(t, err)
		assert.Less(t, time.Since(start), producer.FlushTimeout)
	})

	t.Run("returns at once for a closed producer", func(t *testing.T) {
		p, _ := newUntypedProducer(t, nil)
		p.Close()
		require.ErrorContains(t, p.ProduceRaw(&kafka.Message{Value: []byte("message")}), "failed to queue the message for topic "+untypedTopic)
		start := time.Now()

		err := p.Flush()

		assert.NoError(t, err)
		assert.Less(t, time.Since(start), producer.FlushTimeout)
	})

	t.Run("returns an error for the messages that had no delivery report when the producer closed", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, nil)
		require.NoError(t, cluster.SetBrokerDown(1))
		produceMessages(t, p, 1)
		p.Close()
		start := time.Now()

		err := p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic "+untypedTopic+" had no delivery report when the producer closed")
		assert.Less(t, time.Since(start), producer.FlushTimeout)
	})

	t.Run("returns when the producer closes while it waits", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, nil)
		require.NoError(t, cluster.SetBrokerDown(1))
		produceMessages(t, p, 1)
		closed := make(chan struct{})
		go func() {
			p.Close()
			close(closed)
		}()
		// Close flushes for FlushTimeout before it closes the client, so this flush starts later and still waits
		// at that time.
		time.Sleep(producer.FlushTimeout / 3)
		start := time.Now()

		err := p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic "+untypedTopic+" had no delivery report when the producer closed")
		assert.Less(t, time.Since(start), producer.FlushTimeout)
		<-closed
	})
}

func TestUntypedProducer_Events(t *testing.T) {
	t.Run("gives the delivery report of each message, with the Opaque of the caller", func(t *testing.T) {
		p, _ := newUntypedProducer(t, nil)
		message := &kafka.Message{Value: []byte("message"), Opaque: "opaque of the caller"}
		require.NoError(t, p.ProduceRaw(message))

		report := nextDeliveryReport(t, p)

		assert.NoError(t, report.TopicPartition.Error)
		assert.Equal(t, []byte("message"), report.Value)
		assert.Equal(t, "opaque of the caller", report.Opaque)
		assert.Equal(t, "opaque of the caller", message.Opaque)
	})

	t.Run("gives a delivery report without Opaque when the caller gave none", func(t *testing.T) {
		p, _ := newUntypedProducer(t, nil)
		produceMessages(t, p, 1)

		report := nextDeliveryReport(t, p)

		assert.Nil(t, report.Opaque)
	})

	t.Run("passes on the errors of the client, and does not count them as delivery reports", func(t *testing.T) {
		p, err := producer.NewUntyped(untypedTopic, config.Kafka{BootstrapServers: "127.0.0.1:1"})
		require.NoError(t, err)
		t.Cleanup(p.Close)

		select {
		case event := <-p.Events():
			require.IsType(t, kafka.Error{}, event)
		case <-time.After(10 * time.Second):
			require.Fail(t, "no error of the client arrived")
		}
		produceMessages(t, p, 1)

		err = p.Flush()

		assert.ErrorContains(t, err, "1 messages for topic "+untypedTopic+" had no delivery report after")
	})

	t.Run("ends after Close, with the delivery reports that it holds", func(t *testing.T) {
		p, _ := newUntypedProducer(t, nil)
		produceMessages(t, p, 2)

		p.Close()

		delivered := 0
		for event := range p.Events() {
			if report, ok := event.(*kafka.Message); ok && report.TopicPartition.Error == nil {
				delivered++
			}
		}
		assert.Equal(t, 2, delivered)
	})

	t.Run("has the buffer of confluent-kafka-go by default", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, nil)
		client, err := kafka.NewProducer(&kafka.ConfigMap{"bootstrap.servers": cluster.BootstrapServers()})
		require.NoError(t, err)
		t.Cleanup(client.Close)

		assert.Equal(t, cap(client.Events()), cap(p.Events()))
	})

	t.Run("gives an event only to a reader that waits for it when EventsChannelSize is 0", func(t *testing.T) {
		p, cluster := newUntypedProducer(t, new(0))
		produceMessages(t, p, 3)
		require.NoError(t, p.Flush())
		// The broker answers late, so the reader waits before the delivery report comes.
		require.NoError(t, cluster.SetRoundtripDuration(1, 500*time.Millisecond))
		require.NoError(t, p.ProduceRaw(&kafka.Message{Value: []byte("for the reader")}))

		report := nextDeliveryReport(t, p)

		assert.Equal(t, []byte("for the reader"), report.Value)
	})

	t.Run("refuses a negative EventsChannelSize", func(t *testing.T) {
		_, err := producer.NewUntyped(untypedTopic, config.Kafka{BootstrapServers: "localhost", EventsChannelSize: new(-1)})

		assert.ErrorContains(t, err, "EventsChannelSize must be 0 or more")
	})
}
