package database

import (
	"context"
	"errors"
	"testing"
	"time"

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

func TestCompleteOwnedBackgroundJobWithMetadata_AtomicTransitionAndGuards(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	createUser := func() string {
		t.Helper()
		id := uuid.NewString()
		username := "jobs-meta-" + id[:8]
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			id, username, username+"@example.com",
		); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}

	ownerID := createUser()
	otherID := createUser()

	jobID, err := db.InsertBackgroundJob(ctx, ownerID, "gdpr_export", nil, nil, 0)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}

	// Wrong owner must fail with ErrBackgroundJobNotTransitioned and leave job running.
	if err := db.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, otherID, "gdpr_export", false, "", []byte(`{"ok":true}`), CompleteJobOptions{}); !errors.Is(err, ErrBackgroundJobNotTransitioned) {
		t.Fatalf("wrong owner err = %v, want ErrBackgroundJobNotTransitioned", err)
	}
	// Wrong job type must fail with ErrBackgroundJobNotTransitioned and leave job running.
	if err := db.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, ownerID, "data_import", false, "", []byte(`{"ok":true}`), CompleteJobOptions{}); !errors.Is(err, ErrBackgroundJobNotTransitioned) {
		t.Fatalf("wrong job_type err = %v, want ErrBackgroundJobNotTransitioned", err)
	}

	// Matching owner + type transitions atomically to completed with metadata + finished_at + notification.
	if err := db.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, ownerID, "gdpr_export", false, "", []byte(`{"artifact":{"format":"single_zip"}}`), CompleteJobOptions{}); err != nil {
		t.Fatalf("CompleteOwnedBackgroundJobWithMetadata: %v", err)
	}

	var status string
	var finishedAt *time.Time
	var errCol *string
	var metadata string
	if err := pool.QueryRow(ctx,
		`SELECT status, finished_at, error, metadata::text FROM background_jobs WHERE id = $1`, jobID,
	).Scan(&status, &finishedAt, &errCol, &metadata); err != nil {
		t.Fatalf("query job: %v", err)
	}
	if status != "completed" {
		t.Fatalf("status = %q, want completed", status)
	}
	if finishedAt == nil {
		t.Fatal("finished_at is nil, want non-nil timestamp")
	}
	if errCol != nil {
		t.Fatalf("error = %q, want nil", *errCol)
	}
	if metadata != `{"artifact": {"format": "single_zip"}}` {
		t.Fatalf("metadata = %s, want persisted artifact metadata", metadata)
	}

	var notifCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1 AND category = 'job'`, ownerID).Scan(&notifCount); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if notifCount != 1 {
		t.Fatalf("notification count = %d, want 1", notifCount)
	}

	// Re-completing an already-terminal job must return ErrBackgroundJobNotTransitioned and not duplicate notifications.
	if err := db.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, ownerID, "gdpr_export", true, "late", []byte(`{"late":true}`), CompleteJobOptions{}); !errors.Is(err, ErrBackgroundJobNotTransitioned) {
		t.Fatalf("already-terminal err = %v, want ErrBackgroundJobNotTransitioned", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, ownerID).Scan(&notifCount); err != nil {
		t.Fatalf("count notifications after replay: %v", err)
	}
	if notifCount != 1 {
		t.Fatalf("notification count after replay = %d, want 1", notifCount)
	}
}

func TestClaimOwnedBackgroundJobForRun_ExclusiveQueuedClaim(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	createUser := func() string {
		t.Helper()
		id := uuid.NewString()
		username := "jobs-claim-" + id[:8]
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			id, username, username+"@example.com",
		); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM notifications WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
		})
		return id
	}

	ownerID := createUser()
	otherID := createUser()

	jobID := uuid.NewString()
	initialStartedAt := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx,
		`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
		 VALUES ($1, 'gdpr_export', $2, 'queued', $3, $3)`,
		jobID, ownerID, initialStartedAt,
	); err != nil {
		t.Fatalf("insert queued job: %v", err)
	}

	// Wrong owner must not claim the queued job.
	claimed, err := db.ClaimOwnedBackgroundJobForRun(ctx, jobID, otherID, "gdpr_export")
	if err != nil || claimed {
		t.Fatalf("wrong owner claim = (%v, %v), want (false, nil)", claimed, err)
	}
	// Wrong job type must not claim the queued job.
	claimed, err = db.ClaimOwnedBackgroundJobForRun(ctx, jobID, ownerID, "data_import")
	if err != nil || claimed {
		t.Fatalf("wrong job_type claim = (%v, %v), want (false, nil)", claimed, err)
	}

	// First matching claim transitions queued -> running and updates started_at.
	claimed, err = db.ClaimOwnedBackgroundJobForRun(ctx, jobID, ownerID, "gdpr_export")
	if err != nil || !claimed {
		t.Fatalf("first claim = (%v, %v), want (true, nil)", claimed, err)
	}

	var status string
	var startedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT status, started_at FROM background_jobs WHERE id = $1`, jobID).Scan(&status, &startedAt); err != nil {
		t.Fatalf("query claimed job: %v", err)
	}
	if status != "running" {
		t.Fatalf("status after claim = %q, want running", status)
	}
	if !startedAt.After(initialStartedAt) {
		t.Fatalf("started_at = %s, want after %s", startedAt, initialStartedAt)
	}

	// Second claim on the already-running job must be a clean no-op.
	claimed, err = db.ClaimOwnedBackgroundJobForRun(ctx, jobID, ownerID, "gdpr_export")
	if err != nil || claimed {
		t.Fatalf("second claim on running job = (%v, %v), want (false, nil)", claimed, err)
	}
	var startedAtAfter time.Time
	if err := pool.QueryRow(ctx, `SELECT status, started_at FROM background_jobs WHERE id = $1`, jobID).Scan(&status, &startedAtAfter); err != nil {
		t.Fatalf("query job after duplicate claim: %v", err)
	}
	if status != "running" || !startedAtAfter.Equal(startedAt) {
		t.Fatalf("after duplicate claim status=%q started_at=%s, want running/%s", status, startedAtAfter, startedAt)
	}

	// Terminal jobs and scheduler task rows must never be claimed.
	// Use a fresh user for the queued scheduler task row because ownerID still
	// has an active running gdpr_export covered by idx_bg_jobs_one_gdpr_transfer_active.
	for _, tc := range []struct {
		name    string
		userID  string
		status  string
		taskKey *string
	}{
		{name: "completed", userID: ownerID, status: "completed"},
		{name: "failed", userID: ownerID, status: "failed"},
		{name: "cancelled", userID: ownerID, status: "cancelled"},
		{name: "scheduler_task", userID: otherID, status: "queued", taskKey: func() *string { s := "maintenance.gdpr_artifacts"; return &s }()},
	} {
		id := uuid.NewString()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, job_type, user_id, status, task_key, started_at, updated_at)
			 VALUES ($1, 'gdpr_export', $2, $3, $4, NOW(), NOW())`,
			id, tc.userID, tc.status, tc.taskKey,
		); err != nil {
			t.Fatalf("insert %s job: %v", tc.name, err)
		}
		claimed, err := db.ClaimOwnedBackgroundJobForRun(ctx, id, tc.userID, "gdpr_export")
		if err != nil || claimed {
			t.Fatalf("%s claim = (%v, %v), want (false, nil)", tc.name, claimed, err)
		}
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
