package queue

import (
	"context"
	"errors"
	"testing"
)

func TestInProcessDeliversInPublishOrder(t *testing.T) {
	ctx := context.Background()
	q := NewInProcess()
	defer q.Close()

	want := []string{"a", "b", "c", "d"}
	for _, k := range want {
		if err := q.Publish(ctx, Message{Key: k}); err != nil {
			t.Fatal(err)
		}
	}

	var got []string
	if err := q.Drain(ctx, func(_ context.Context, m Message) error {
		got = append(got, m.Key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("drained %d messages, published %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("delivered %v, published %v", got, want)
		}
	}
}

// A failed handler must not consume its message. A transport that
// acknowledges work it did not do turns a retryable failure into silent data
// loss, which for an ingestion run means a batch that is quietly short.
func TestInProcessLeavesUnacknowledgedWorkPending(t *testing.T) {
	ctx := context.Background()
	q := NewInProcess()
	defer q.Close()

	for _, k := range []string{"a", "b", "c"} {
		if err := q.Publish(ctx, Message{Key: k}); err != nil {
			t.Fatal(err)
		}
	}

	boom := errors.New("handler failed")
	seen := 0
	err := q.Drain(ctx, func(_ context.Context, m Message) error {
		seen++
		if m.Key == "b" {
			return boom
		}
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Drain returned %v, want the handler's error", err)
	}
	if seen != 2 {
		t.Fatalf("the handler saw %d messages before the failure, want 2", seen)
	}

	// A retry picks up exactly where it stopped: "b" and "c", not "c" alone.
	var retried []string
	if err := q.Drain(ctx, func(_ context.Context, m Message) error {
		retried = append(retried, m.Key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(retried) != 2 || retried[0] != "b" || retried[1] != "c" {
		t.Fatalf("the retry drained %v, want [b c]", retried)
	}
}

func TestInProcessDrainOfAnEmptyQueueReturns(t *testing.T) {
	q := NewInProcess()
	defer q.Close()

	called := false
	if err := q.Drain(context.Background(), func(context.Context, Message) error {
		called = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("an empty queue delivered a message")
	}
}

func TestInProcessDrainHonoursContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	q := NewInProcess()
	defer q.Close()

	if err := q.Publish(ctx, Message{Key: "a"}); err != nil {
		t.Fatal(err)
	}
	cancel()

	if err := q.Drain(ctx, func(context.Context, Message) error {
		t.Fatal("a cancelled drain delivered a message")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Drain returned %v, want context.Canceled", err)
	}
}
