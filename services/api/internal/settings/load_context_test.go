package settings

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

type loadQuery struct {
	Querier
	query func(context.Context) (pgx.Rows, error)
}

func (q loadQuery) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return q.query(ctx)
}

type loadRows struct {
	pgx.Rows
	value string
	read  bool
}

func (r *loadRows) Next() bool {
	if r.read {
		return false
	}
	r.read = true
	return true
}
func (r *loadRows) Scan(dest ...any) error {
	*dest[0].(*string) = "smtp.host"
	*dest[1].(*string) = r.value
	*dest[2].(*bool) = false
	return nil
}
func (*loadRows) Close()     {}
func (*loadRows) Err() error { return nil }
func fixedLoad(value string) loadQuery {
	return loadQuery{query: func(context.Context) (pgx.Rows, error) { return &loadRows{value: value}, nil }}
}

func TestLoadContextBoundsWaitingAndQuery(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	for _, waiting := range []bool{false, true} {
		t.Run(map[bool]string{false: "query", true: "waiting"}[waiting], func(t *testing.T) {
			store := &SettingsStore{loadTimeout: 30 * time.Millisecond, cache: map[string]CachedSetting{"smtp.host": {Value: "previous"}}, lastLoad: time.Now()}
			store.loadOnce.Do(func() { store.loadGate = make(chan struct{}, 1) })
			if waiting {
				store.loadGate <- struct{}{}
				defer func() { <-store.loadGate }()
			}
			called := false
			q := loadQuery{query: func(ctx context.Context) (pgx.Rows, error) { called = true; <-ctx.Done(); return nil, ctx.Err() }}
			start := time.Now()
			err := store.loadCacheFrom(t.Context(), q)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error=%v", err)
			}
			if time.Since(start) > time.Second {
				t.Fatal("load exceeded bound")
			}
			if called == waiting {
				t.Errorf("query called=%v, waiting=%v", called, waiting)
			}
			if store.cache["smtp.host"].Value != "previous" || !store.lastLoad.IsZero() {
				t.Fatal("failed load must retain values and become stale")
			}
		})
	}
}

func TestLoadCanceledSnapshotIsNotPublished(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := &SettingsStore{cache: map[string]CachedSetting{"smtp.host": {Value: "previous"}}, afterLoadReadForTest: cancel}
	if err := store.loadCacheFrom(ctx, fixedLoad("discarded")); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	if store.cache["smtp.host"].Value != "previous" {
		t.Fatal("canceled snapshot published")
	}
	store.afterLoadReadForTest = nil
	if err := store.loadCacheFrom(t.Context(), fixedLoad("current")); err != nil {
		t.Fatal(err)
	}
	if store.cache["smtp.host"].Value != "current" || store.lastLoad.IsZero() {
		t.Fatal("later load did not publish")
	}
}

func TestLoadSerializationPublishesLatestSnapshot(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	store := &SettingsStore{}
	started, release := make(chan struct{}), make(chan struct{})
	oldDone := make(chan error, 1)
	go func() {
		oldDone <- store.loadCacheFrom(t.Context(), loadQuery{query: func(context.Context) (pgx.Rows, error) {
			close(started)
			<-release
			return &loadRows{value: "old"}, nil
		}})
	}()
	<-started
	newerDone := make(chan error, 1)
	go func() { newerDone <- store.loadCacheFrom(t.Context(), fixedLoad("new")) }()
	close(release)
	if err := <-oldDone; err != nil {
		t.Fatal(err)
	}
	if err := <-newerDone; err != nil {
		t.Fatal(err)
	}
	if store.cache["smtp.host"].Value != "new" {
		t.Fatal("older snapshot overwrote newer load")
	}
}

func TestLoadDoesNotPublishAcrossInvalidation(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	store := &SettingsStore{cache: map[string]CachedSetting{"smtp.host": {Value: "previous"}}}
	store.afterLoadReadForTest = func() { store.invalidateCache(nil) }
	if err := store.loadCacheFrom(t.Context(), fixedLoad("old")); err == nil {
		t.Fatal("superseded load succeeded")
	}
	if store.cache["smtp.host"].Value != "previous" || !store.lastLoad.IsZero() {
		t.Fatal("superseded snapshot became current")
	}
	store.afterLoadReadForTest = nil
	if err := store.loadCacheFrom(t.Context(), fixedLoad("new")); err != nil {
		t.Fatal(err)
	}
	if store.cache["smtp.host"].Value != "new" || store.lastLoad.IsZero() {
		t.Fatal("new snapshot not published")
	}
}
