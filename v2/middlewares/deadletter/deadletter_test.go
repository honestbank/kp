package deadletter_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/honestbank/kp/v2/internal/retrycounter"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/honestbank/kp/v2/middlewares/deadletter"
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
		middleware := deadletter.NewDeadletterMiddleware(nil, 2, nil)
		assert.NotPanics(t, func() {
			err := middleware.Process(context.Background(), nil, func(ctx context.Context, item *kafka.Message) error {
				return nil
			})
			assert.NoError(t, err)
		})
	})

	t.Run("if the retry count is less than threshold it simply returns error", func(t *testing.T) {
		middleware := deadletter.NewDeadletterMiddleware(newProducer(func(item *kafka.Message) error {
			return nil
		}), 2, func(err error) {
			t.FailNow()
		})
		msg := &kafka.Message{}
		retrycounter.SetCount(msg, 0)
		err := middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.Error(t, err)
		retrycounter.SetCount(msg, 1)
		err = middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.Error(t, err)
		retrycounter.SetCount(msg, 2)
		err = middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.NoError(t, err)
	})

	t.Run("if producing returns error, we get a callback", func(t *testing.T) {
		called := false
		middleware := deadletter.NewDeadletterMiddleware(newProducer(func(item *kafka.Message) error {
			return errors.New("random error")
		}), 1, func(err error) {
			called = true
		})
		msg := &kafka.Message{}
		retrycounter.SetCount(msg, 2)
		middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.True(t, called)
	})

	t.Run("if created via builder without optional callbacks, it works the same", func(t *testing.T) {
		middleware := deadletter.NewBuilder().Build(nil, 2)
		assert.NotPanics(t, func() {
			err := middleware.Process(context.Background(), nil, func(ctx context.Context, item *kafka.Message) error {
				return nil
			})
			assert.NoError(t, err)
		})
	})

	t.Run("if created via builder with optional callbacks, it should trigger the callback", func(t *testing.T) {
		onSuccessCount := 0
		onSuccess := func() { onSuccessCount++ }
		middleware := deadletter.NewBuilder().OnSuccess(onSuccess).Build(nil, 2)
		assert.NotPanics(t, func() {
			err := middleware.Process(context.Background(), nil, func(ctx context.Context, item *kafka.Message) error {
				return nil
			})
			assert.NoError(t, err)
		})
		assert.Equal(t, 1, onSuccessCount)
	})

	t.Run("it should trigger the retry and deadletter callback", func(t *testing.T) {
		onRetryCount := 0
		onRetry := func(error) { onRetryCount++ }
		onDeadLetterCount := 0
		onDeadLetter := func(error) { onDeadLetterCount++ }
		middleware := deadletter.NewBuilder().
			OnRetry(onRetry).
			OnDeadLetter(onDeadLetter).
			OnProduceErrors(func(err error) { t.FailNow() }).
			Build(newProducer(func(item *kafka.Message) error {
				return nil
			}), 2)
		msg := &kafka.Message{}
		retrycounter.SetCount(msg, 0)
		err := middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.Error(t, err)
		assert.Equal(t, 1, onRetryCount)
		retrycounter.SetCount(msg, 1)
		err = middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.Error(t, err)
		assert.Equal(t, 2, onRetryCount)
		retrycounter.SetCount(msg, 2)
		err = middleware.Process(context.Background(), msg, func(ctx context.Context, item *kafka.Message) error {
			return errors.New("random error")
		})
		assert.NoError(t, err)
		assert.Equal(t, 1, onDeadLetterCount)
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

func TestDeadletter_Close(t *testing.T) {
	t.Run("flushes the producer", func(t *testing.T) {
		producer := &flushRecorder{}
		closer, ok := deadletter.NewBuilder().Build(producer, 3).(io.Closer)
		require.True(t, ok)

		err := closer.Close()

		assert.NoError(t, err)
		assert.Equal(t, 1, producer.flushes)
	})

	t.Run("returns the flush error", func(t *testing.T) {
		errFlush := errors.New("flush failed")
		closer, ok := deadletter.NewBuilder().Build(&flushRecorder{err: errFlush}, 3).(io.Closer)
		require.True(t, ok)

		assert.ErrorIs(t, closer.Close(), errFlush)
	})

	t.Run("flushes one time when it is closed again", func(t *testing.T) {
		producer := &flushRecorder{err: errors.New("flush failed")}
		closer, ok := deadletter.NewBuilder().Build(producer, 3).(io.Closer)
		require.True(t, ok)
		require.Error(t, closer.Close())

		err := closer.Close()

		assert.NoError(t, err)
		assert.Equal(t, 1, producer.flushes)
	})

	t.Run("does nothing for a producer without Flush", func(t *testing.T) {
		closer, ok := deadletter.NewBuilder().Build(rawOnlyProducer{}, 3).(io.Closer)
		require.True(t, ok)

		assert.NoError(t, closer.Close())
	})
}
