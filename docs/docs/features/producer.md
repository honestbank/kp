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
