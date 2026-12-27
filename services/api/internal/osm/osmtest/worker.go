package osmtest

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// ImportWorker migrates an empty test database and starts a job owned by
// the worker identified on every connection in the pool.
func ImportWorker(t testing.TB, url string) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.RuntimeParams["skadia.worker_id"] = "import-worker"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrate.Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	job := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs(id,user_id,job_type,status,worker_id)
		VALUES($1,'system','test_import','running','import-worker')`, job); err != nil {
		t.Fatal(err)
	}
	return pool, job
}
