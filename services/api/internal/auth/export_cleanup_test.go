package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

func TestStartupSweepDeletesExpiredArtifactsAndKeepsHistorySummary(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	store, err := gdprartifacts.NewLocalStore(t.TempDir()+"/exports", t.TempDir()+"/imports")
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}
	userID := createArtifactExportUser(t, pool)
	jobID := uuid.NewString()
	writer, err := store.CreateWriter(ctx, gdprartifacts.ObjectSpec{
		Kind:        "export",
		UserID:      userID,
		JobID:       jobID,
		Role:        gdprartifacts.RoleSingleZIP,
		Name:        "export.zip",
		ContentType: "application/zip",
		ExpiresAt:   time.Now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateWriter: %v", err)
	}
	if _, err := writer.Write([]byte("expired export")); err != nil {
		t.Fatalf("write: %v", err)
	}
	ref, err := writer.Commit(ctx)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	metadata, err := gdprartifacts.MergeArtifactJSON(nil, gdprartifacts.Artifact{
		Version:   1,
		Format:    gdprartifacts.ArtifactFormatSingleZIP,
		ExpiresAt: time.Now().Add(-time.Hour),
		Objects:   []gdprartifacts.ObjectRef{ref},
	})
	if err != nil {
		t.Fatalf("MergeArtifactJSON: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		 VALUES ($1, 'gdpr_export', $2, 'completed', NOW() - INTERVAL '2 hours', NOW() - INTERVAL '2 hours', $3::jsonb)`,
		jobID, userID, metadata); err != nil {
		t.Fatalf("insert job: %v", err)
	}

	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: store}
	if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
		t.Fatalf("RunGDPRArtifactMaintenance: %v", err)
	}

	stat, err := store.Stat(ctx, ref)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if stat.State != gdprartifacts.ObjectMissing {
		t.Fatalf("artifact state = %s, want missing", stat.State)
	}
	var updated []byte
	if err := pool.QueryRow(ctx, `SELECT metadata FROM background_jobs WHERE id=$1`, jobID).Scan(&updated); err != nil {
		t.Fatalf("select metadata: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(updated, &obj); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if len(obj["artifact"]) > 0 || len(obj["download_sessions"]) > 0 {
		t.Fatalf("expired metadata kept live artifact/session refs: %s", updated)
	}
	if len(obj["sha256"]) == 0 || len(obj["size_bytes"]) == 0 || len(obj["artifact_format"]) == 0 {
		t.Fatalf("expired metadata missing history summary: %s", updated)
	}
}

func TestStartupSweepPreservesExportRefsWhenDeleteFails(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	store, err := gdprartifacts.NewLocalStore(t.TempDir()+"/exports", t.TempDir()+"/imports")
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}
	userID := createArtifactExportUser(t, pool)
	jobID := uuid.NewString()
	writer, err := store.CreateWriter(ctx, gdprartifacts.ObjectSpec{
		Kind:        "export",
		UserID:      userID,
		JobID:       jobID,
		Role:        gdprartifacts.RoleSingleZIP,
		Name:        "export.zip",
		ContentType: "application/zip",
		ExpiresAt:   time.Now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateWriter: %v", err)
	}
	if _, err := writer.Write([]byte("expired export")); err != nil {
		t.Fatalf("write: %v", err)
	}
	ref, err := writer.Commit(ctx)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	metadata, err := gdprartifacts.MergeArtifactJSON(nil, gdprartifacts.Artifact{
		Version:   1,
		Format:    gdprartifacts.ArtifactFormatSingleZIP,
		ExpiresAt: time.Now().Add(-time.Hour),
		Objects:   []gdprartifacts.ObjectRef{ref},
	})
	if err != nil {
		t.Fatalf("MergeArtifactJSON: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		 VALUES ($1, 'gdpr_export', $2, 'completed', NOW() - INTERVAL '2 hours', NOW() - INTERVAL '2 hours', $3::jsonb)`,
		jobID, userID, metadata); err != nil {
		t.Fatalf("insert job: %v", err)
	}

	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: deleteFailStore{Store: store}}
	if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
		t.Fatalf("RunGDPRArtifactMaintenance: %v", err)
	}

	var updated []byte
	if err := pool.QueryRow(ctx, `SELECT metadata FROM background_jobs WHERE id=$1`, jobID).Scan(&updated); err != nil {
		t.Fatalf("select metadata: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(updated, &obj); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if len(obj["artifact"]) == 0 {
		t.Fatalf("artifact refs were stripped after delete failure: %s", updated)
	}
}

func TestUnpublishedExportCleanupKeepsReservationWhenPrefixDeleteFails(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	userID := createArtifactExportUser(t, pool)
	jobID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		 VALUES ($1, 'gdpr_export', $2, 'running', NOW(), NOW(), '{}'::jsonb)`,
		jobID, userID); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO gdpr_artifact_reservations
			(job_id, user_id, backend, kind, reserved_bytes, expires_at)
		VALUES ($1, $2, 'local', 'export', 1024, NOW() + INTERVAL '1 hour')`,
		jobID, userID); err != nil {
		t.Fatalf("insert reservation: %v", err)
	}
	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: deletePrefixFailStore{}}

	if err := h.cleanupUnpublishedExportArtifacts(ctx, userID, jobID); err == nil {
		t.Fatal("expected prefix deletion to fail")
	}

	var released bool
	if err := pool.QueryRow(ctx, `SELECT released_at IS NOT NULL FROM gdpr_artifact_reservations WHERE job_id=$1`, jobID).Scan(&released); err != nil {
		t.Fatalf("select reservation: %v", err)
	}
	if released {
		t.Fatal("reservation released despite prefix delete failure")
	}
}

func TestStartupSweepDoesNotAbortUnscopedIncompleteMultipartUploads(t *testing.T) {
	var calls int32
	h := &Handler{ArtifactStore: abortRecordingStore{calls: &calls}}
	ctx := t.Context()

	if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
		t.Fatalf("RunGDPRArtifactMaintenance: %v", err)
	}

	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("AbortIncompleteUploads calls = %d, want 0 for unscoped startup cleanup", got)
	}
}

type deleteFailStore struct {
	gdprartifacts.Store
}

type deletePrefixFailStore struct{}

func (s deletePrefixFailStore) CreateWriter(context.Context, gdprartifacts.ObjectSpec) (gdprartifacts.ObjectWriter, error) {
	return nil, fmt.Errorf("unused")
}

func (s deletePrefixFailStore) Open(context.Context, gdprartifacts.ObjectRef, *gdprartifacts.RangeSpec) (gdprartifacts.ObjectReader, error) {
	return nil, fmt.Errorf("unused")
}

func (s deletePrefixFailStore) OpenReaderAt(context.Context, gdprartifacts.ObjectRef) (gdprartifacts.SizedReaderAt, error) {
	return nil, fmt.Errorf("unused")
}

func (s deletePrefixFailStore) Stat(context.Context, gdprartifacts.ObjectRef) (gdprartifacts.ObjectStat, error) {
	return gdprartifacts.ObjectStat{}, fmt.Errorf("unused")
}

func (s deletePrefixFailStore) Delete(context.Context, gdprartifacts.ObjectRef) error {
	return fmt.Errorf("unused")
}

func (s deletePrefixFailStore) DeletePrefix(context.Context, gdprartifacts.ArtifactPrefix) error {
	return fmt.Errorf("delete prefix failed")
}

func (s deleteFailStore) Delete(context.Context, gdprartifacts.ObjectRef) error {
	return fmt.Errorf("delete failed")
}

type abortRecordingStore struct {
	calls *int32
}

func (s abortRecordingStore) CreateWriter(context.Context, gdprartifacts.ObjectSpec) (gdprartifacts.ObjectWriter, error) {
	return nil, fmt.Errorf("unused")
}

func (s abortRecordingStore) Open(context.Context, gdprartifacts.ObjectRef, *gdprartifacts.RangeSpec) (gdprartifacts.ObjectReader, error) {
	return nil, fmt.Errorf("unused")
}

func (s abortRecordingStore) OpenReaderAt(context.Context, gdprartifacts.ObjectRef) (gdprartifacts.SizedReaderAt, error) {
	return nil, fmt.Errorf("unused")
}

func (s abortRecordingStore) Stat(context.Context, gdprartifacts.ObjectRef) (gdprartifacts.ObjectStat, error) {
	return gdprartifacts.ObjectStat{}, fmt.Errorf("unused")
}

func (s abortRecordingStore) Delete(context.Context, gdprartifacts.ObjectRef) error {
	return fmt.Errorf("unused")
}

func (s abortRecordingStore) DeletePrefix(context.Context, gdprartifacts.ArtifactPrefix) error {
	return fmt.Errorf("unused")
}

func (s abortRecordingStore) AbortIncompleteUploads(context.Context, gdprartifacts.ArtifactPrefix) error {
	atomic.AddInt32(s.calls, 1)
	return nil
}
