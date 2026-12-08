---
sidebar_position: 8
---

The retry middleware is a utility middleware that automatically retries processing a message in case of failure. When a message processing fails, the middleware produces the message to a retry topic. The middleware uses the `Producer` interface to produce the message, which means that the user can choose any Kafka client that implements this interface to produce the message.

:::tip
We send the message to the worker's retry topic to avoid delays in retries causing the consumer to lag.
:::

:::warning
Before you execute the Run method of KP, the retry topic must exist in Kafka. Failing to do so will produce the message to the retry topic, but it won't be attempted till next start of KP.
:::


The middleware also allows the user to specify a callback function, onProduceErrors, which is called in case of any error while producing the message. This can be useful for logging or handling any errors while producing the message.

To use the retry middleware, simply add it to the middleware chain and pass in a Producer implementation and the `onProduceErrors` callback function.

```go
retryMw := retry.NewRetryMiddleware(myProducer, func(err error) {
    fmt.Println(err)
})
kp.AddMiddleware(retryMw)
```

Note that the retry middleware should be added towards the end of the middleware chain, after all the processing middlewares. This is because the retry middleware should only be triggered in case of a processing failure and not for any other failure.

Before `Run` returns, it flushes the producer if the producer has a `Flush() error` method, as the producers of KP do. `Run` does this through the `Close` of the middleware, and only the first `Close` flushes, so give each processor its own retry middleware. The flush of a KP producer waits until each retry message in its queue has its delivery report, for at most `producer.FlushTimeout`. If messages have no delivery report after that time, `Run` returns an error. These messages have no delivery report yet: the producer can still deliver them, for example when you close it, because `Close` flushes again. If the service exits before that, the messages can be lost.

A flush without an error does not show that Kafka accepted each message, because a delivery report can hold an error. Read the delivery reports from `Events()` of the producer to find these messages.

The producer stays open: close it only after every `Run` that uses it returns.

The retry middleware also increments a retry count on the message headers for every retry. This can be useful for tracking the number of times a message has been retried. The retry count can be retrieved using the `retry_count` middleware.

When a message exceeds the configured retry limit, it ignores the message by default. See [next page](./deadletter.md) to configure deadletters.
