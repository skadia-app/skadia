package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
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
	// A reservation on another backend must also protect a matching local object.
	if _, err := pool.Exec(ctx, `INSERT INTO gdpr_artifact_reservations
        (job_id, user_id, backend, kind, reserved_bytes, expires_at)
        VALUES ($1, $2, 's3', 'export', 4096, NOW() - INTERVAL '1 hour')`, jobID, userID); err != nil {
		t.Fatal(err)
	}
	if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	if stat, err := store.Stat(ctx, ref); err != nil || stat.State != gdprartifacts.ObjectPresent {
		t.Fatalf("export removed despite a different reservation backend: %v, %v", stat.State, err)
	}
	if tag, err := pool.Exec(ctx, `UPDATE gdpr_artifact_reservations SET backend='local'
        WHERE job_id=$1 AND released_at IS NULL`, jobID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected an outstanding reservation: %v, %v", tag, err)
	}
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

	if _, err := pool.Exec(ctx, `
		INSERT INTO gdpr_artifact_reservations
			(job_id, user_id, backend, kind, reserved_bytes, expires_at)
		VALUES ($1, $2, 'local', 'export', 1024, NOW() + INTERVAL '1 hour')`,
		jobID, userID); err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: failingExportStore{store}}
	if err := h.RunGDPRArtifactMaintenance(ctx); err == nil {
		t.Fatal("expected expired export cleanup failure")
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

	h.ArtifactStore = failingExportAbort{store}
	if err := h.cleanupExpiredExportArtifacts(ctx); err == nil {
		t.Fatal("expected multipart cleanup failure")
	}
	if stat, err := store.Stat(ctx, ref); err != nil || stat.State != gdprartifacts.ObjectMissing {
		t.Fatalf("expired object: state=%s err=%v", stat.State, err)
	}
	var pending bool
	if err := pool.QueryRow(ctx, `SELECT j.metadata ? 'artifact' AND r.released_at IS NULL
		FROM background_jobs j JOIN gdpr_artifact_reservations r ON r.job_id=j.id
		WHERE j.id=$1`, jobID).Scan(&pending); err != nil || !pending {
		t.Fatalf("pending export: %v err=%v", pending, err)
	}
	h.ArtifactStore = store
	if err := h.cleanupExpiredExportArtifacts(ctx); err != nil {
		t.Fatal(err)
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

func TestMissingTransferBaseWithoutPendingJob(t *testing.T) {
	pool := testdb.Open(t)
	id := createArtifactExportUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
	})
	exp, imp := t.TempDir(), t.TempDir()
	store, err := gdprartifacts.NewLocalStore(exp, imp)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{exp, imp} {
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: store}
	if err := h.DeleteAccountTransfers(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	job := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO background_jobs(id,user_id,job_type,status,metadata)
 VALUES ($1,$2,'data_import','failed','{"artifact":{"objects":[{"backend":"local"}]}}')`, job, id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO gdpr_artifact_reservations
 (job_id,user_id,backend,kind,reserved_bytes,expires_at) VALUES ($1,$2,'local','import',10,now())`, job, id); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteAccountTransfers(t.Context(), id); err == nil {
		t.Fatal("expected missing base error")
	}
	if err := h.releaseGDPRArtifactCapacity(t.Context(), job, id, 0); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteAccountTransfers(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO background_jobs(id,user_id,job_type,status,metadata)
 VALUES ($1,$2,'gdpr_export','completed','{"artifact":{"objects":[{"backend":"local"}]}}')`, uuid.NewString(), id); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteAccountTransfers(t.Context(), id); err == nil {
		t.Fatal("expected missing export base error")
	}
	if err := os.Mkdir(exp, 0700); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteAccountTransfers(t.Context(), id); err != nil {
		t.Fatalf("empty replacement export directory: %v", err)
	}
}

type failingExportStore struct{ *gdprartifacts.LocalStore }

type failingExportAbort struct{ *gdprartifacts.LocalStore }

func (failingExportAbort) AbortIncompleteUploads(context.Context, gdprartifacts.ArtifactPrefix) error {
	return fmt.Errorf("abort failed")
}

func (failingExportStore) DeletePrefix(context.Context, gdprartifacts.ArtifactPrefix) error {
	return fmt.Errorf("delete failed")
}

func TestExpiredExportSkipsUnreadableMetadata(t *testing.T) {
	pool := testdb.Open(t)
	id := createArtifactExportUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
	})
	store, err := gdprartifacts.NewLocalStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: store}
	for _, raw := range []string{`{"artifact":null}`, `{"artifact":"unknown"}`} {
		job := uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO background_jobs(id,user_id,job_type,status,metadata) VALUES($1,$2,'gdpr_export','completed',$3::jsonb)`, job, id, raw); err != nil {
			t.Fatal(err)
		}
		if err := h.cleanupExpiredExportArtifacts(t.Context()); err != nil {
			t.Fatal(err)
		}
		var unchanged bool
		if err := pool.QueryRow(t.Context(), `SELECT metadata=$2::jsonb FROM background_jobs WHERE id=$1`, job, raw).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("metadata unchanged: %v %v", unchanged, err)
		}
	}
}

func TestExpiredExportRetainsPreviousStoreReference(t *testing.T) {
	pool := testdb.Open(t)
	id := createArtifactExportUser(t, pool)
	job := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
	})
	ref := gdprartifacts.ObjectRef{UserID: id, JobID: job, Kind: "export", Backend: "s3", Bucket: "previous", Key: id + "/" + job + "/archive.zip", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ContentType: "application/zip", Role: gdprartifacts.RoleSingleZIP, Name: "archive.zip"}
	metadata, err := gdprartifacts.MergeArtifactJSON(nil, gdprartifacts.Artifact{Version: 1, Format: gdprartifacts.ArtifactFormatSingleZIP, ExpiresAt: time.Now().Add(-time.Hour), Objects: []gdprartifacts.ObjectRef{ref}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO background_jobs(id,user_id,job_type,status,metadata) VALUES($1,$2,'gdpr_export','completed',$3)`, job, id, metadata); err != nil {
		t.Fatal(err)
	}
	store, err := gdprartifacts.NewLocalStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{DB: &database.DB{Pool: pool}, ArtifactStore: store}
	if err := h.cleanupExpiredExportArtifacts(t.Context()); err != nil {
		t.Fatalf("maintenance should skip a previous store: %v", err)
	}
	var retained bool
	if err := pool.QueryRow(t.Context(), `SELECT metadata ? 'artifact' FROM background_jobs WHERE id=$1`, job).Scan(&retained); err != nil || !retained {
		t.Fatalf("reference retained: %v %v", retained, err)
	}
}

func TestTransferCleanupDatabaseReason(t *testing.T) {
	cause := &pgconn.PgError{Code: "23505", Message: "example account", Detail: "sample object"}
	err := transferDBError("job lookup failure", "", cause)
	const want = "job lookup failure: database error (SQLSTATE 23505)"
	if err.Error() != want || storagecleanup.Reason(err) != want {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}
