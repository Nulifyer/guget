package nuget

import (
	"context"
	"errors"
	"testing"
)

// A lookup another lock write started, and cancelled by ending first, is
// asked again under the waiting write's context.
func TestAwaitSharedAsksAgainAfterAnotherWriteEnded(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	get := func() *future[int] {
		calls++
		if calls == 1 {
			return start(ended, func() (int, error) { return 0, ended.Err() })
		}
		return start(context.Background(), func() (int, error) { return 7, nil })
	}
	v, err := awaitShared(context.Background(), get)
	if err != nil || v != 7 || calls != 2 {
		t.Fatalf("got %d, %v after %d lookups; want 7 after 2", v, err, calls)
	}

	// A failure under a live context is the answer.
	failed := errors.New("source failed")
	calls = 0
	_, err = awaitShared(context.Background(), func() *future[int] {
		calls++
		return start(context.Background(), func() (int, error) { return 0, failed })
	})
	if !errors.Is(err, failed) || calls != 1 {
		t.Fatalf("got %v after %d lookups; want the failure after 1", err, calls)
	}

	// The waiting write's own end is its answer.
	mine, stop := context.WithCancel(context.Background())
	stop()
	calls = 0
	_, err = awaitShared(mine, func() *future[int] {
		calls++
		return start(ended, func() (int, error) { return 0, ended.Err() })
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("got %v after %d lookups; want canceled after 1", err, calls)
	}
}
