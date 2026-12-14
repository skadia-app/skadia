package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestCompleteBackgroundJob_PersistsErrorAndDoesNotOverwriteCancelledJob(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	username := "jobs-test-" + userID[:8]
	email := username + "@example.com"
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
		userID, username, email,
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	defer func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()

	name := "Test Region"
	jobID, err := db.InsertBackgroundJob(ctx, userID, "osm_import", nil, &name, 100)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}

	// Simulate user cancellation before worker finishes.
	if err := db.CompleteBackgroundJob(ctx, jobID, true, "cancelled"); err != nil {
		t.Fatalf("cancel job: %v", err)
	}

	// Racing completion call must NOT overwrite status back to 'completed' or emit a second notification.
	if err := db.CompleteBackgroundJob(ctx, jobID, false, ""); err != nil {
		t.Fatalf("racing complete: %v", err)
	}

	var status string
	var errCol *string
	if err := pool.QueryRow(ctx, `SELECT status, error FROM background_jobs WHERE id = $1`, jobID).Scan(&status, &errCol); err != nil {
		t.Fatalf("query job: %v", err)
	}
	if status != "failed" {
		t.Errorf("status = %q, want failed", status)
	}
	if errCol == nil || *errCol != "cancelled" {
		t.Errorf("error = %v, want %q", errCol, "cancelled")
	}

	var notifCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, userID).Scan(&notifCount); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	// A cancellation notifies nobody, and the racing completion matches no
	// row, so it notifies nobody either.
	if notifCount != 0 {
		t.Errorf("notification count = %d, want 0 (cancelled job, racing complete)", notifCount)
	}
}

func TestOsmLiftsMultiRegionDuplicateOsmID_ImportLiftSegmentsDeterministic(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	username := "lift-dup-" + userID[:8]
	email := username + "@example.com"
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
		userID, username, email,
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	defer func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()

	const dupOSMID int64 = 98765432101
	defer func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM segments WHERE osm_lift_id = $1`, dupOSMID); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()
	defer func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM osm_lifts WHERE osm_id = $1`, dupOSMID); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()

	// Seed two cross-border copies of the same lift (one with richer metadata/longer geom).
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_lifts (osm_id, name, aerialway, geom, source_region) VALUES
			($1, NULL, NULL, ST_GeomFromText('LINESTRING(7.50 46.50, 7.51 46.51)', 4326), 'region_b'),
			($1, 'Border Gondola', 'gondola', ST_GeomFromText('LINESTRING(7.50 46.50, 7.52 46.52)', 4326), 'region_a')
	`, dupOSMID); err != nil {
		t.Fatalf("insert duplicate osm_lifts: %v", err)
	}

	if _, err := db.ImportLiftSegments(ctx, userID); err != nil {
		t.Fatalf("ImportLiftSegments with duplicate osm_id failed: %v", err)
	}

	var segCount int
	var segName string
	if err := pool.QueryRow(ctx, `SELECT count(*), min(name) FROM segments WHERE osm_lift_id = $1`, dupOSMID).Scan(&segCount, &segName); err != nil {
		t.Fatalf("query imported lift segments: %v", err)
	}
	if segCount != 1 {
		t.Fatalf("imported lift segment count = %d, want 1", segCount)
	}
	if segName != "Border Gondola" {
		t.Errorf("imported lift segment name = %q, want %q (deterministic tie-breaker)", segName, "Border Gondola")
	}
}
