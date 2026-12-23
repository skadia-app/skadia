package handler

import (
	"context"
	"testing"
	"time"
)

// The INSERT of a background job survives a client disconnect but not a
// stalled database: its context is not cancelled with the request and ends
// after jobInsertTimeout.
func TestJobInsertContext_DetachedAndBounded(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := jobInsertContext(parent)
	defer cancel()
	cancelParent()
	if ctx.Err() != nil {
		t.Fatalf("insert context ended with the request: %v", ctx.Err())
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("insert context has no deadline")
	}
	if left := time.Until(deadline); left <= 0 || left > jobInsertTimeout {
		t.Errorf("deadline in %s, want at most %s", left, jobInsertTimeout)
	}
	if jobInsertTimeout != 10*time.Second {
		t.Errorf("timeout = %s", jobInsertTimeout)
	}
}
