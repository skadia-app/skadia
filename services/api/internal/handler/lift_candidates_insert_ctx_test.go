package handler

import (
	"context"
	"testing"
	"time"
)

// The INSERT of a lift recompute job survives a client disconnect but not a
// stalled database: its context is not cancelled with the request and ends
// after liftJobInsertTimeout.
func TestLiftJobInsertContext_DetachedAndBounded(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := liftJobInsertContext(parent)
	defer cancel()
	cancelParent()
	if ctx.Err() != nil {
		t.Fatalf("insert context ended with the request: %v", ctx.Err())
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("insert context has no deadline")
	}
	if left := time.Until(deadline); left <= 0 || left > liftJobInsertTimeout {
		t.Errorf("deadline in %s, want at most %s", left, liftJobInsertTimeout)
	}
	if liftJobInsertTimeout != 10*time.Second {
		t.Errorf("timeout = %s", liftJobInsertTimeout)
	}
}
