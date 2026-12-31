package auth

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// insertTransferWorker inserts a task_workers row whose heartbeat is age old.
func insertTransferWorker(t *testing.T, pool *pgxpool.Pool, age time.Duration) string {
	t.Helper()
	id := "test-" + uuid.NewString()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO task_workers (worker_id, hostname, heartbeat_at, runs_tasks)
		VALUES ($1, 'test-host', now() - make_interval(secs => $2), true)`, id, age.Seconds()); err != nil {
		t.Fatalf("insert task worker: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM task_workers WHERE worker_id = $1`, id)
	})
	return id
}

// insertTransferJob inserts a GDPR transfer row for a fresh user. workerID,
// when set, is written after the insert (the stamping trigger fills it from
// the session only).
func insertTransferJob(t *testing.T, pool *pgxpool.Pool, jobType, status string, age time.Duration, workerID string, metadata string) string {
	t.Helper()
	ctx := context.Background()
	userID := createArtifactExportUser(t, pool)
	jobID := uuid.NewString()
	if metadata == "" {
		metadata = "{}"
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		VALUES ($1, $2, $3, $4, now() - make_interval(secs => $5), now() - make_interval(secs => $5), $6::jsonb)`,
		jobID, jobType, userID, status, age.Seconds(), metadata); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if workerID != "" {
		if _, err := pool.Exec(ctx, `UPDATE background_jobs SET worker_id = $2 WHERE id = $1`, jobID, workerID); err != nil {
			t.Fatalf("set worker id: %v", err)
		}
	}
	return jobID
}

type transferRow struct {
	status      string
	hasFilePath bool
}

func readTransferRow(t *testing.T, pool *pgxpool.Pool, jobID string) transferRow {
	t.Helper()
	var r transferRow
	if err := pool.QueryRow(context.Background(),
		`SELECT status, COALESCE(metadata ? 'file_path', false) FROM background_jobs WHERE id = $1`, jobID).
		Scan(&r.status, &r.hasFilePath); err != nil {
		t.Fatalf("read job %s: %v", jobID, err)
	}
	return r
}

func TestGDPRArtifactMaintenance_StaleRuleSparesLiveWorkers(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	alive := insertTransferWorker(t, pool, 0)
	dead := insertTransferWorker(t, pool, 10*time.Minute)

	const stale = 45 * time.Minute
	exportAlive := insertTransferJob(t, pool, "gdpr_export", "running", stale, alive, "")
	exportDead := insertTransferJob(t, pool, "gdpr_export", "running", stale, dead, "")
	exportUnstamped := insertTransferJob(t, pool, "gdpr_export", "running", stale, "", "")
	exportFresh := insertTransferJob(t, pool, "gdpr_export", "running", time.Minute, dead, "")
	importAlive := insertTransferJob(t, pool, "data_import", "running", stale, alive, "")
	importDead := insertTransferJob(t, pool, "data_import", "running", stale, dead, "")

	h := &Handler{DB: &database.DB{Pool: pool}}
	if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
		t.Fatalf("RunGDPRArtifactMaintenance: %v", err)
	}

	for id, want := range map[string]string{
		exportAlive:     "running",
		exportDead:      "failed",
		exportUnstamped: "failed",
		exportFresh:     "running",
		importAlive:     "running",
		importDead:      "failed",
	} {
		if got := readTransferRow(t, pool, id).status; got != want {
			t.Errorf("job %s status = %q, want %q", id, got, want)
		}
	}
}

func TestGDPRArtifactMaintenance_ClearsFilePathOnlyWithoutLiveOwner(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	alive := insertTransferWorker(t, pool, 0)
	dead := insertTransferWorker(t, pool, 10*time.Minute)

	const expired = 26 * time.Hour
	meta := func(worker string) string {
		if worker == "" {
			return `{"file_path": "/tmp/skadia-export-legacy.zip"}`
		}
		return `{"file_path": "/tmp/skadia-export-legacy.zip", "file_worker_id": "` + worker + `"}`
	}
	ownedAlive := insertTransferJob(t, pool, "gdpr_export", "completed", expired, "", meta(alive))
	ownedDead := insertTransferJob(t, pool, "gdpr_export", "completed", expired, "", meta(dead))
	legacy := insertTransferJob(t, pool, "gdpr_export", "failed", expired, "", meta(""))
	recent := insertTransferJob(t, pool, "gdpr_export", "completed", time.Hour, "", meta(""))
	importAlive := insertTransferJob(t, pool, "data_import", "completed", expired, "",
		`{"file_path": "/tmp/skadia-import-legacy.zip", "file_worker_id": "`+alive+`"}`)
	importLegacy := insertTransferJob(t, pool, "data_import", "completed", expired, "",
		`{"file_path": "/tmp/skadia-import-legacy.zip"}`)
	// A stale row whose file belongs to a live instance keeps its path for
	// that instance, even though the row itself is failed.
	staleOwnedAlive := insertTransferJob(t, pool, "gdpr_export", "running", 45*time.Minute, dead, meta(alive))

	h := &Handler{DB: &database.DB{Pool: pool}}
	if err := h.RunGDPRArtifactMaintenance(ctx); err != nil {
		t.Fatalf("RunGDPRArtifactMaintenance: %v", err)
	}

	for id, want := range map[string]bool{
		ownedAlive:      true,
		ownedDead:       false,
		legacy:          false,
		recent:          true,
		importAlive:     true,
		importLegacy:    false,
		staleOwnedAlive: true,
	} {
		if got := readTransferRow(t, pool, id).hasFilePath; got != want {
			t.Errorf("job %s has file_path = %v, want %v", id, got, want)
		}
	}
	if got := readTransferRow(t, pool, staleOwnedAlive).status; got != "failed" {
		t.Errorf("stale row of a dead worker status = %q, want failed", got)
	}
}

func TestLocalTransferFileCleanup_OwnRowsAndTempSweep(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	me := insertTransferWorker(t, pool, 0)
	other := insertTransferWorker(t, pool, 0)

	writeFile := func(name string, age time.Duration) string {
		path := filepath.Join(tmp, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		mt := time.Now().Add(-age)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatalf("chtimes %s: %v", name, err)
		}
		return path
	}
	ownExpired := writeFile("skadia-export-own-expired.zip", time.Hour)
	ownStale := writeFile("skadia-import-own-stale.zip", time.Hour)
	ownRecent := writeFile("skadia-export-own-recent.zip", time.Hour)
	foreign := writeFile("skadia-export-foreign.zip", time.Hour)
	oldOrphan := writeFile("skadia-export-orphan.zip", 26*time.Hour)
	oldUnrelated := writeFile("unrelated-file.zip", 26*time.Hour)
	oldOrphanDir := filepath.Join(tmp, "skadia-import-orphan")
	if err := os.Mkdir(oldOrphanDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	old := time.Now().Add(-26 * time.Hour)
	if err := os.Chtimes(oldOrphanDir, old, old); err != nil {
		t.Fatalf("chtimes dir: %v", err)
	}

	meta := func(path, worker string) string {
		return `{"file_path": "` + path + `", "file_worker_id": "` + worker + `"}`
	}
	expiredJob := insertTransferJob(t, pool, "gdpr_export", "completed", 26*time.Hour, "", meta(ownExpired, me))
	staleJob := insertTransferJob(t, pool, "data_import", "running", 45*time.Minute, "", meta(ownStale, me))
	recentJob := insertTransferJob(t, pool, "gdpr_export", "completed", time.Hour, "", meta(ownRecent, me))
	foreignJob := insertTransferJob(t, pool, "gdpr_export", "completed", 26*time.Hour, "", meta(foreign, other))

	checked, _ := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: checked}}
	if err := h.RunLocalTransferFileCleanup(dbaccount.System(ctx, dbaccount.Jobs), me); err != nil {
		t.Fatalf("RunLocalTransferFileCleanup: %v", err)
	}

	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	for path, want := range map[string]bool{
		ownExpired:   false,
		ownStale:     false,
		ownRecent:    true,
		foreign:      true,
		oldOrphan:    false,
		oldOrphanDir: false,
		oldUnrelated: true,
	} {
		if got := exists(path); got != want {
			t.Errorf("%s exists = %v, want %v", filepath.Base(path), got, want)
		}
	}
	for id, want := range map[string]bool{
		expiredJob: false,
		staleJob:   false,
		recentJob:  true,
		foreignJob: true,
	} {
		if got := readTransferRow(t, pool, id).hasFilePath; got != want {
			t.Errorf("job %s has file_path = %v, want %v", id, got, want)
		}
	}
}
