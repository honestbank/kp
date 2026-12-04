package retry_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/honestbank/kp/v2/internal/retrycounter"
	"github.com/honestbank/kp/v2/middlewares/retry"
	"github.com/honestbank/kp/v2/producer"
)

type producerMock struct {
	produceRaw func(message *kafka.Message) error
}

func (r producerMock) Flush() error {
	return nil
}

func (r producerMock) Produce(context context.Context, message any) error {
	return nil
}

func (r producerMock) ProduceRaw(message *kafka.Message) error {
	return r.produceRaw(message)
}

func (r producerMock) Events() <-chan kafka.Event { return nil }

func (r producerMock) Close() {}

func newProducer(cb func(item *kafka.Message) error) producer.Producer[any] {
	return producerMock{produceRaw: cb}
}

func TestRetry_Process(t *testing.T) {
	t.Run("if message processing succeeds, it returns nil without retrying", func(t *testing.T) {
		middleware := retry.NewRetryMiddleware(nil, nil)
		assert.NotPanics(t, func() {
			err := middleware.Process(context.Background(), nil, func(ctx context.Context, item *kafka.Message) error {
				return nil
			})
			assert.NoError(t, err)
		})
	})

	t.Run("producing message works and increments the retry count", func(t *testing.T) {
		middleware := retry.NewRetryMiddleware(newProducer(func(item *kafka.Message) error {
			return nil
		}), func(err error) {
			t.FailNow()
		})
		msg := &kafka.Message{}
		middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			assert.Equal(t, 0, retrycounter.GetCount(item))
			return errors.New("random error")
		})
		middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			assert.Equal(t, 1, retrycounter.GetCount(item))
			return errors.New("random error")
		})
		middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			assert.Equal(t, 2, retrycounter.GetCount(item))
			return errors.New("random error")
		})
	})

	t.Run("if producing fails while retrying, we get a callback", func(t *testing.T) {
		called := false
		middleware := retry.NewRetryMiddleware(newProducer(func(item *kafka.Message) error {
			return errors.New("some error")
		}), func(err error) {
			called = true
		})
		msg := &kafka.Message{}
		middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			assert.Equal(t, 0, retrycounter.GetCount(item))
			return errors.New("random error")
		})
		assert.True(t, called)
	})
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

type rawOnlyProducer struct{}

func (rawOnlyProducer) ProduceRaw(*kafka.Message) error { return nil }

func TestRetry_Close(t *testing.T) {
	t.Run("flushes the producer", func(t *testing.T) {
		producer := &flushRecorder{}
		closer, ok := retry.NewRetryMiddleware(producer, func(error) {}).(io.Closer)
		require.True(t, ok)

		err := closer.Close()

		assert.NoError(t, err)
		assert.Equal(t, 1, producer.flushes)
	})

	t.Run("returns the flush error", func(t *testing.T) {
		errFlush := errors.New("flush failed")
		closer, ok := retry.NewRetryMiddleware(&flushRecorder{err: errFlush}, func(error) {}).(io.Closer)
		require.True(t, ok)

		assert.ErrorIs(t, closer.Close(), errFlush)
	})

	t.Run("flushes one time when it is closed again", func(t *testing.T) {
		producer := &flushRecorder{err: errors.New("flush failed")}
		closer, ok := retry.NewRetryMiddleware(producer, func(error) {}).(io.Closer)
		require.True(t, ok)
		require.Error(t, closer.Close())

		err := closer.Close()

		assert.NoError(t, err)
		assert.Equal(t, 1, producer.flushes)
	})

	t.Run("does nothing for a producer without Flush", func(t *testing.T) {
		closer, ok := retry.NewRetryMiddleware(rawOnlyProducer{}, func(error) {}).(io.Closer)
		require.True(t, ok)

		assert.NoError(t, closer.Close())
	})
}
