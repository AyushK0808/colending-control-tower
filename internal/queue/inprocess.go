package queue

import (
	"context"
	"fmt"
	"sync"
)

// InProcess is the default transport: a bounded in-memory queue with no
// external dependency.
//
// It is not a degraded stand-in for Redis. It is the transport the test suite
// and the reproducible demo path run on, precisely because it removes a
// process from the reproducibility argument. The Redis implementation exists
// to show the same code path survives a real broker, not because the results
// differ.
type InProcess struct {
	mu       sync.Mutex
	pending  []Message
	consumed int
	closed   bool
}

// NewInProcess returns an empty in-process queue.
func NewInProcess() *InProcess { return &InProcess{} }

// Name identifies the transport in the run record.
func (q *InProcess) Name() string { return "in-process" }

// Publish appends a message.
func (q *InProcess) Publish(_ context.Context, m Message) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return fmt.Errorf("queue: publish to a closed in-process queue")
	}
	q.consumed++
	m.ID = fmt.Sprintf("%d-0", q.consumed)
	q.pending = append(q.pending, m)
	return nil
}

// Drain delivers pending messages in publish order until none remain.
//
// A message is removed only once fn has returned nil. An error leaves it and
// everything after it in place, so the run can be retried without having
// silently swallowed work.
func (q *InProcess) Drain(ctx context.Context, fn func(context.Context, Message) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		q.mu.Lock()
		if len(q.pending) == 0 {
			q.mu.Unlock()
			return nil
		}
		m := q.pending[0]
		q.mu.Unlock()

		if err := fn(ctx, m); err != nil {
			return err
		}

		q.mu.Lock()
		q.pending = q.pending[1:]
		q.mu.Unlock()
	}
}

// Close marks the queue closed to further publishes.
func (q *InProcess) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	return nil
}
