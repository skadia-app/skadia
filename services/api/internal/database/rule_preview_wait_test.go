package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// All application connections a rule preview needs while it reads share one
// waiting time, and the time spent on the answers does not count.
func TestRulePreviewSharesItsWait(t *testing.T) {
	pool, sw := strict.Open(t)
	cfg := pool.Config()
	cfg.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(single.Close)
	app := &DB{Pool: single, Accounts: sw}
	if err := app.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.ReadonlyPool.Close)
	owner := uuid.NewString()
	ctx := dbaccount.As(t.Context(), owner)
	const wait = 400 * time.Millisecond
	preview := app.ForRulePreview(app.ReadonlyPool, wait)
	if err := preview.withPreviewConn(ctx, func(*pgxpool.Conn) error { time.Sleep(wait); return nil }); err != nil {
		t.Fatal(err)
	}
	lookups := func(ctx context.Context, db *DB) (errs []error) {
		err := db.RulePreviewTx(ctx, owner, func(tx pgx.Tx) error {
			for _, draft := range []bool{false, true} {
				_, err := db.PreviewSegments(tx, draft)(ctx, owner, uuid.NewString())
				errs = append(errs, err)
			}
			_, err := db.PreviewTagRemovals(ctx, tx, owner, []string{uuid.NewString()})
			errs = append(errs, err)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return errs
	}
	for _, err := range lookups(ctx, preview) {
		if err != nil {
			t.Fatalf("with a free connection: %v", err)
		}
	}

	held, err := single.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	begun := time.Now()
	for _, err := range lookups(ctx, preview) {
		if !errors.Is(err, ErrPreviewBusy) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("without a free connection: %v", err)
		}
	}
	if waited := time.Since(begun); waited > 2*wait {
		t.Errorf("three lookups waited %v, want at most %v together", waited, wait)
	}

	// The shorter limit of the call wins and is reported as such.
	short, cancel := context.WithTimeout(ctx, wait/4)
	defer cancel()
	next := app.ForRulePreview(app.ReadonlyPool, time.Minute)
	if err := next.withPreviewConn(short, func(*pgxpool.Conn) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ended call: %v", err)
	}
	held.Release()
	for _, err := range lookups(ctx, app.ForRulePreview(app.ReadonlyPool, wait)) {
		if err != nil {
			t.Errorf("next preview: %v", err)
		}
	}
}

// Without a reader of its own a preview asks for everything on the connection
// it already has.
func TestRulePreviewSharedPoolNeedsNoSecondConnection(t *testing.T) {
	pool, sw := strict.Open(t)
	cfg := pool.Config()
	cfg.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(single.Close)
	db := (&DB{Pool: single, Accounts: sw}).ForRulePreview(single, 0)
	owner := uuid.NewString()
	ctx := dbaccount.As(t.Context(), owner)
	if err := db.RulePreviewTx(ctx, owner, func(tx pgx.Tx) error {
		for _, draft := range []bool{false, true} {
			if ok, err := db.PreviewSegments(tx, draft)(ctx, owner, uuid.NewString()); ok || err != nil {
				t.Errorf("draft=%v: %v, %v", draft, ok, err)
			}
		}
		_, err := db.PreviewTagRemovals(ctx, tx, owner, []string{uuid.NewString()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
