package vmlock

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestExclusiveLeaseMakesOthersWaitUntilClosed(t *testing.T) {
	rootDir := t.TempDir()
	lease, err := NewExclusiveLease(t.Context(), rootDir, "source")
	if err != nil {
		t.Fatalf("new exclusive lease: %v", err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	waiterCtx, cancelWaiter := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelWaiter()
	waiter := make(chan error, 1)
	go func() {
		next, err := NewExclusiveLease(waiterCtx, rootDir, "source")
		if err == nil {
			err = next.Close()
		}
		waiter <- err
	}()

	readerCtx, cancelReader := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelReader()
	if _, err := NewSharedLease(readerCtx, rootDir, "source"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shared lease beside the exclusive one: %v, want it to wait until its deadline", err)
	}
	assertWriterWaitsFor(t, rootDir, func() {
		if err := lease.Close(); err != nil {
			t.Fatalf("close exclusive lease: %v", err)
		}
		if err := <-waiter; err != nil {
			t.Fatalf("second exclusive lease after the first closed: %v", err)
		}
	})
}

func TestExclusiveLeaseClosedTwiceLeavesTheNextHolderItsFile(t *testing.T) {
	rootDir := t.TempDir()
	first, err := NewExclusiveLease(t.Context(), rootDir, "source")
	if err != nil {
		t.Fatalf("first lease: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first lease: %v", err)
	}
	next, err := NewExclusiveLease(t.Context(), rootDir, "source")
	if err != nil {
		t.Fatalf("next lease: %v", err)
	}
	defer next.Close()

	if err := first.Close(); err != nil {
		t.Fatalf("close first lease again: %v", err)
	}
	if _, err := os.Stat(Path(rootDir, "source")); err != nil {
		t.Errorf("the next holder's lock file: %v", err)
	}
}
