package importer

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestSchedulePostImportHookDebouncesSameUser(t *testing.T) {
	t.Parallel()

	called := make(chan string, 2)
	svc := &Service{
		PostImportDebounce: 50 * time.Millisecond,
		PostImportHook: func(_ context.Context, userID string) {
			called <- userID
		},
	}

	svc.schedulePostImportHook(context.Background(), "user-1")
	time.Sleep(10 * time.Millisecond)
	svc.schedulePostImportHook(context.Background(), "user-1")

	select {
	case got := <-called:
		t.Fatalf("hook fired before debounce elapsed for %s", got)
	case <-time.After(30 * time.Millisecond):
	}

	select {
	case got := <-called:
		if got != "user-1" {
			t.Fatalf("hook user = %q, want user-1", got)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("hook did not fire after debounce elapsed")
	}

	select {
	case got := <-called:
		t.Fatalf("hook fired more than once, second user %s", got)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestServiceCloseStopsPendingPostImportTimers(t *testing.T) {
	t.Parallel()

	called := make(chan string, 2)
	svc := &Service{
		PostImportDebounce: 40 * time.Millisecond,
		PostImportHook: func(_ context.Context, userID string) {
			called <- userID
		},
	}

	svc.schedulePostImportHook(context.Background(), "user-1")
	svc.Close()
	// Scheduling again after Close must be ignored.
	svc.schedulePostImportHook(context.Background(), "user-2")

	select {
	case got := <-called:
		t.Fatalf("hook fired after Close for %s", got)
	case <-time.After(80 * time.Millisecond):
	}
}

// The hook runs after the import has returned. It works as the account of
// that import, also when the import's context has ended.
func TestPostImportHookKeepsTheImportIdentity(t *testing.T) {
	pool, _ := strict.Open(t)
	user := uuid.NewString()
	owner := make(chan string, 1)
	svc := &Service{PostImportDebounce: time.Millisecond, PostImportHook: func(ctx context.Context, _ string) {
		var got string
		if err := pool.QueryRow(ctx, "SELECT current_setting('app.current_user_id')").Scan(&got); err != nil {
			got = err.Error()
		}
		owner <- got
	}}
	ctx, cancel := context.WithCancel(dbaccount.As(t.Context(), user))
	svc.schedulePostImportHook(ctx, user)
	cancel()
	if got := <-owner; got != user {
		t.Fatalf("hook ran as %q, want the importing account", got)
	}
}
