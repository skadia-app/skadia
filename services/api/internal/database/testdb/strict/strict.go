// Package strict opens program connections independently of fixture setup.
package strict

import (
	"maps"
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
	return open(t, dbaccount.Strict, nil, observers...)
}

// OpenProbe checks the exact diagnostics of a mode-specific negative control.
func OpenProbe(t testing.TB, mode dbaccount.Mode, expected map[string]uint64) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	return open(t, mode, maps.Clone(expected))
}

func open(t testing.TB, mode dbaccount.Mode, expected map[string]uint64, observers ...pgx.QueryTracer) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(observers) > 0 {
		cfg.ConnConfig.Tracer = multitracer.New(observers...)
	}
	sw := dbaccount.NewSwitch(mode)
	if err = sw.Install(cfg); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		if !maps.Equal(sw.ReportCounts(), expected) {
			t.Errorf("database identity checks: %v", sw.ReportCounts())
		}
	})
	return pool, sw
}
