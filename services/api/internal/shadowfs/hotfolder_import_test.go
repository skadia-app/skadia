package shadowfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestHotfolderFileClaimAcrossInstances(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first := &database.DB{}
	first.Pool, first.Accounts = strict.Open(t)
	second := &database.DB{}
	second.Pool, second.Accounts = strict.Open(t)
	const userID = "00000000-0000-0000-0000-000000000001"
	path := filepath.Join(t.TempDir(), "example.fit")
	other := filepath.Join(t.TempDir(), "example.fit")
	for _, p := range []string{path, other} {
		if err := os.WriteFile(p, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	failure := errors.New("import failed")
	owner := GuardHotfolderImports(ctx, first, func(context.Context, string, string) error {
		close(entered)
		select {
		case <-release:
			return failure
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() { done <- owner(userID, path) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("first callback did not run: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var calls int
	peer := GuardHotfolderImports(ctx, second, func(account context.Context, id, p string) error {
		if owner, ok := dbaccount.Viewer(account); !ok || owner != id {
			t.Fatal(owner, id)
		}
		calls++
		return os.Remove(p)
	})
	if err := peer(userID, path); err != nil || calls != 0 {
		t.Fatalf("concurrent import of same file, calls=%d err=%v", calls, err)
	}
	if err := peer("00000000-0000-0000-0000-000000000002", other); err != nil || calls != 1 {
		t.Fatalf("same filename in another account blocked, calls=%d err=%v", calls, err)
	}
	unblock()
	if err := <-done; !errors.Is(err, failure) {
		t.Fatalf("import error lost: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "test" {
		t.Fatalf("failed import lost source: %v", err)
	}
	if err := peer(userID, path); err != nil || calls != 2 {
		t.Fatalf("retry failed: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("successful import left source: %v", err)
	}
	if err := peer(userID, path); err != nil || calls != 2 {
		t.Fatalf("late event repeated import: %v", err)
	}
}
