---
sidebar_position: 1
---

# Producer
KP exposes a producer that can produce avro formatted messages, this ensures backwards compatibility through schema registry.

:::tip
Initializing a producer also publishes the schema to schema registry, this allows you to fail the startup of your application if the schema has a breaking change.
:::

### Example {#example}
The following example sends a message to a Kafka topic if the type `UserLoggedIn` is backwards compatiable.

:::tip
Please check [this page](../introduction/configuration.md) for detailed configuration option
:::

```go
package main

import (
	"context"
	"github.com/honestbank/kp/v2/producer"
)

type UserLoggedIn struct {
	UserID string `avro:"user_id"`
}

func main() {
	p, err := producer.New[UserLoggedIn]("topic-name", getConfig())
	defer p.Flush()
	if err != nil {
		panic(err)
	}
	err = p.Produce(context.Background(), UserLoggedIn{})
	if err != nil {
		panic(err)
    }
}

func getConfig() any {
    return nil // return your config
}
```

### Delivery reports {#delivery-reports}
`Produce` only puts the message in the queue of the Kafka client. If the client refuses the message, `Produce` returns an error that wraps the `kafka.Error` of the client: use `errors.As` to read it. The result for each message comes later as a delivery report on `Events()`: a `*kafka.Message` whose `TopicPartition.Error` is `nil` if Kafka accepted the message.

KP reads the events of the Kafka client and keeps them in the buffer of `Events()`. The size of the buffer is `EventsChannelSize` in the configuration, `1000000` by default. While the buffer is full, KP drops the new events. Thus, if your code waits for the delivery report of each message, the buffer must have room for all the events that can come before your code reads them. With a size of `0`, KP keeps no events: a reader gets only the events that come while it waits.

`Flush()` waits until each message that was in the queue before the call has its delivery report, for at most `producer.FlushTimeout`. It does not wait for the messages that come later. It returns an error if some of these messages have no delivery report after that time. It also returns an error if they have none and the producer is closed. The broker can have written a message that has no delivery report, so the error does not show that the message is lost. `Close()` flushes, and then closes the producer and `Events()`.

If you need to produce Kafka messages with keys, you can use context to pass `MessageKey`:

```go
package main

import (
	"context"
	"github.com/honestbank/kp/v2/producer"
)


type UserLoggedIn struct {
	UserID string `avro:"user_id"`
}

func doSomething(p producer.Producer[UserLoggedIn]) error {
	return p.Produce(context.WithValue(context.Background(), producer.MessageKey, []byte("my-key")), UserLoggedIn{})
}
```

### Wait for the broker {#sync}
`Produce` returns when librdkafka has the message in its queue. At that time, the broker may not have the message yet. If your service commits its own state after the send, use `producer.NewSync`. Its `Produce` returns when the delivery report of the message comes: the partition and the offset that the broker wrote, or the delivery error.

Set `MessageTimeoutMs` at least 2 seconds below the time that the context has left when you call `Produce`. librdkafka reports a message that it could not deliver about a second after `MessageTimeoutMs`, so the report then comes before the context ends. With `0`, librdkafka has no time limit.

```go
package main

import (
	"context"
	"time"

	"github.com/honestbank/kp/v2/config"
	"github.com/honestbank/kp/v2/producer"
)

type UserLoggedIn struct {
	UserID string `avro:"user_id"`
}

func newProducer() (producer.SyncProducer[UserLoggedIn], error) {
	kafkaConfig := config.Kafka{BootstrapServers: "localhost:9092", MessageTimeoutMs: new(8000)}.WithDefaults()

	return producer.NewSync[UserLoggedIn]("topic-name", config.KPConfig{KafkaConfig: kafkaConfig, SchemaRegistryConfig: getSchemaRegistryConfig()})
}

func send(ctx context.Context, p producer.SyncProducer[UserLoggedIn]) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := p.Produce(ctx, UserLoggedIn{})

	return err
}

func getSchemaRegistryConfig() config.SchemaRegistry {
	return config.SchemaRegistry{} // return your config
}
```

`Close()` lets the queued messages finish for up to `producer.FlushTimeout`. After that, the calls that still wait return `producer.ErrClosed`, and `Produce` refuses new messages. This producer has no `Events()`: it reports a failure only through the error of `Produce`.

:::caution
The broker can write a message that `Produce` did not confirm. This occurs if the context ends while `Produce` waits for the delivery report, if the producer closes in that time (`producer.ErrClosed`), or if the delivery times out after librdkafka sent the message. Make sure that the consumers of the topic process a repeated message only one time.
:::
