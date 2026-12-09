// Package flushonce flushes the producer of a middleware when the chain closes.
package flushonce

import (
	"fmt"
	"sync"
)

type flusher interface {
	Flush() error
}

// Closer flushes the producer if it has a Flush() error method, and leaves the producer open. Only the first call
// flushes; later calls return nil.
type Closer struct {
	producer any
	name     string
	once     *sync.Once
}

// New returns the Closer of producer. name names the producer in the flush error, for example "retry".
func New(producer any, name string) Closer {
	return Closer{producer: producer, name: name, once: &sync.Once{}}
}

func (c Closer) Close() error {
	f, ok := c.producer.(flusher)
	if !ok {
		return nil
	}
	var err error
	c.once.Do(func() { err = f.Flush() })
	if err != nil {
		return fmt.Errorf("failed to flush the %s producer: %w", c.name, err)
	}

	return nil
}
