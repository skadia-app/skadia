package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestBeginGeodataJob(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	owner := "geodata-" + uuid.NewString()[:8]
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, owner)
	}
	t.Cleanup(cleanup)

	if busy, err := GeodataSlotBusy(ctx, pool); err != nil || busy {
		t.Fatalf("precondition: geodata slot busy=%v err=%v; another running geodata job is in the test database", busy, err)
	}

	insertTopLevel := func(tx pgx.Tx) error {
		_, err := db.InsertBackgroundJobTx(ctx, tx, owner, "osm_import", nil, nil, 0)
		return err
	}
	seedRunning := func(t *testing.T, jobType string, resourceClass *string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
			INSERT INTO background_jobs (user_id, job_type, status, resource_class)
			VALUES ($1, $2, 'running', $3)`, owner+"-other", jobType, resourceClass); err != nil {
			t.Fatalf("seed running %s: %v", jobType, err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, owner+"-other")
		})
	}
	countOwn := func(t *testing.T) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE user_id = $1`, owner).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	t.Run("free slot runs fn and commits", func(t *testing.T) {
		t.Cleanup(cleanup)
		busy, err := db.BeginGeodataJob(ctx, insertTopLevel)
		if err != nil || busy {
			t.Fatalf("BeginGeodataJob = (%v, %v), want (false, nil)", busy, err)
		}
		if n := countOwn(t); n != 1 {
			t.Fatalf("rows = %d, want 1", n)
		}
		// The inserted row now occupies the slot.
		called := false
		busy, err = db.BeginGeodataJob(ctx, func(pgx.Tx) error { called = true; return nil })
		if err != nil || !busy || called {
			t.Fatalf("second BeginGeodataJob = (%v, %v, called=%v), want (true, nil, false)", busy, err, called)
		}
	})

	geodata := ResourceClassGeodata
	for _, tc := range []struct {
		name          string
		jobType       string
		resourceClass *string
	}{
		{"running legacy top-level job", "brouter_segment_build", nil},
		{"running child job type", "osm_enrichment", nil},
		{"running region deletion", "osm_delete", nil},
		{"running row of resource class geodata", "geodata.osm_update", &geodata},
	} {
		t.Run("busy against "+tc.name, func(t *testing.T) {
			t.Cleanup(cleanup)
			seedRunning(t, tc.jobType, tc.resourceClass)
			called := false
			busy, err := db.BeginGeodataJob(ctx, func(pgx.Tx) error { called = true; return nil })
			if err != nil || !busy || called {
				t.Fatalf("BeginGeodataJob = (%v, %v, called=%v), want (true, nil, false)", busy, err, called)
			}
		})
	}

	t.Run("finished geodata jobs and other running jobs do not block", func(t *testing.T) {
		t.Cleanup(cleanup)
		if _, err := pool.Exec(ctx, `
			INSERT INTO background_jobs (user_id, job_type, status, finished_at)
			VALUES ($1, 'osm_import', 'failed', now()), ($1, 'weather_backfill', 'completed', now())`, owner+"-other"); err != nil {
			t.Fatalf("seed: %v", err)
		}
		seedRunning(t, "weather_backfill", nil)
		busy, err := db.BeginGeodataJob(ctx, insertTopLevel)
		if err != nil || busy {
			t.Fatalf("BeginGeodataJob = (%v, %v), want (false, nil)", busy, err)
		}
	})

	t.Run("fn error rolls back", func(t *testing.T) {
		t.Cleanup(cleanup)
		boom := errors.New("boom")
		busy, err := db.BeginGeodataJob(ctx, func(tx pgx.Tx) error {
			if err := insertTopLevel(tx); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) || busy {
			t.Fatalf("BeginGeodataJob = (%v, %v), want (false, boom)", busy, err)
		}
		if n := countOwn(t); n != 0 {
			t.Fatalf("rows = %d after rollback, want 0", n)
		}
	})

	t.Run("held lock reports busy after the timeout", func(t *testing.T) {
		t.Cleanup(cleanup)
		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder: %v", err)
		}
		defer holder.Rollback(ctx)
		if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, ResourceLockName(ResourceClassGeodata)); err != nil {
			t.Fatalf("hold lock: %v", err)
		}
		start := time.Now()
		called := false
		busy, err := db.BeginGeodataJob(ctx, func(pgx.Tx) error { called = true; return nil })
		if err != nil || !busy || called {
			t.Fatalf("BeginGeodataJob = (%v, %v, called=%v), want (true, nil, false)", busy, err, called)
		}
		if waited := time.Since(start); waited < 4*time.Second || waited > 30*time.Second {
			t.Fatalf("waited %s for the lock, want about 5 s", waited)
		}
	})
}
