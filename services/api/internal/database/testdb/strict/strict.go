// Package strict opens program connections independently of fixture setup.
package strict

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Open requires an explicit identity on each checkout. The caller must use
// the same switch for dedicated connections and transaction scopes.
func Open(t testing.TB, observers ...pgx.QueryTracer) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(observers) > 0 {
		cfg.ConnConfig.Tracer = multitracer.New(observers...)
	}
	sw := dbaccount.NewSwitch(dbaccount.Strict)
	if err = sw.Install(cfg); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if sw.Reports() != 0 {
			t.Errorf("database identity checks: %v", sw.ReportCounts())
		}
	})
	return pool, sw
}
