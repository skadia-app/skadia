package importer

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type importStatisticsTrace struct {
	calls        atomic.Int32
	afterAnalyze func()
	afterBusy    func()
	lockAttempts atomic.Int32
}

func (tr *importStatisticsTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(q.SQL, "ANALYZE ") {
		tr.calls.Add(1)
	}
	if strings.Contains(q.SQL, "'activity_import_statistics'") {
		tr.lockAttempts.Add(1)
	}
	return ctx
}

func (tr *importStatisticsTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, q pgx.TraceQueryEndData) {
	if tr.afterBusy != nil && tr.lockAttempts.Load() > 0 && q.CommandTag.String() == "ROLLBACK" {
		tr.afterBusy()
	}
	if tr.afterAnalyze != nil && q.CommandTag.String() == "ANALYZE" && q.Err == nil {
		tr.afterAnalyze()
	}
}

func statisticsImportDB(t *testing.T, e *ivEnv, tr pgx.QueryTracer) *database.DB {
	t.Helper()
	cfg := e.db.Pool.Config()
	cfg.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.svc.DB = &database.DB{Pool: pool}
	return e.svc.DB
}

func TestImportStatisticsIndependentFiles(t *testing.T) {
	e := finishEnv(t, "local", 0)
	run := func(strategy ConflictStrategy, want int32, bodies ...string) {
		t.Helper()
		tr := &importStatisticsTrace{}
		db := statisticsImportDB(t, e, tr)
		for _, body := range bodies {
			if _, err := e.finish(e.ctx, body, ImportMetadata{ConflictStrategy: strategy}); err != nil {
				t.Fatal(err)
			}
		}
		if tr.calls.Load() != 0 {
			t.Fatal("synchronous refresh during import")
		}
		db.Close()
		if got := tr.calls.Load(); got != want {
			t.Fatalf("after %v: %d refreshes, want %d", bodies, got, want)
		}
	}
	run(StrategyEnrichMissing, 1, "A")
	run(StrategySkip, 0, "A")
	run(StrategyReplaceAll, 1, "B", "C", "D")
}

func TestImportStatisticsFailureKeepsRecording(t *testing.T) {
	failure := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.HasPrefix(sql, "ANALYZE ") }}
	e := finishEnv(t, "local", 0)
	db := statisticsImportDB(t, e, failure)
	if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	failure.Require(t)
	e.assertOriginal("A")
}

func TestImportStatisticsConcurrentJobs(t *testing.T) {
	first, other := finishEnv(t, "local", 0), finishEnv(t, "local", 0)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	secondTrace := &importStatisticsTrace{afterBusy: unblock}
	b := statisticsImportDB(t, other, secondTrace)
	// Hold A's transaction open until B has committed and tried the busy lock.
	started := make(chan struct{})
	a := statisticsImportDB(t, first, &importStatisticsTrace{afterAnalyze: func() {
		close(started)
		<-release
	}})
	if _, err := first.finish(first.ctx, "A", ImportMetadata{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { a.Close(); close(done) }()
	defer func() { unblock(); <-done }()
	select {
	case <-started:
	case <-done:
		t.Fatal("first refresh did not run")
	}
	if _, err := other.finish(other.ctx, "B", ImportMetadata{}); err != nil {
		t.Fatal(err)
	}
	other.assertOriginal("B")
	// B's first transaction has to release its connection before retrying.
	b.Close()
	if secondTrace.calls.Load() != 1 || secondTrace.lockAttempts.Load() < 2 {
		t.Fatalf("second refreshes=%d, attempts=%d", secondTrace.calls.Load(), secondTrace.lockAttempts.Load())
	}
}
