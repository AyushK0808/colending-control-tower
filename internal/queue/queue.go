// Package queue is the ingestion transport.
//
// Two implementations sit behind one interface, and the same code path runs
// over both. REDIS_ENABLED=false selects an in-process channel — no external
// dependency, which is what lets the whole deterministic path be exercised by
// `go test ./...` on a clean machine. REDIS_ENABLED=true selects a Redis
// Stream with a consumer group and a single draining consumer.
//
// The invariant this package must not break: no financial outcome may depend
// on message arrival order. The transport moves *work items* — "this file is
// ready to be read" — not financial decisions. Every read that decides an
// outcome carries its own ORDER BY over stored fields. That is why a single
// draining consumer is sufficient and why swapping the transport cannot
// change a rupee.
package queue

import "context"

// Message is one unit of work.
type Message struct {
	// ID is assigned by the transport on publish.
	ID string
	// Key names the work item. For ingestion it is the file's relative path.
	Key string
	// Body carries the payload. Ingestion puts the file's content hash here,
	// so a consumer can verify it is reading the bytes that were announced.
	Body []byte
}

// Queue is the transport contract.
type Queue interface {
	// Publish appends a message.
	Publish(ctx context.Context, m Message) error
	// Drain delivers every pending message to fn, one at a time, in publish
	// order, and returns once nothing is left. A message is acknowledged only
	// after fn returns nil; the first error stops the drain and leaves the
	// remainder pending, so a failed run can be resumed rather than having
	// silently consumed work it did not do.
	Drain(ctx context.Context, fn func(context.Context, Message) error) error
	// Name identifies the transport in the run record.
	Name() string
	// Close releases any resources.
	Close() error
}
