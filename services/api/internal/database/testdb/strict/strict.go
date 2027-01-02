// Package strict opens program connections independently of fixture setup.
package strict

import (
	"context"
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
	return open(t, testdb.RequireSafeDSN(t), dbaccount.Strict, nil, observers...)
}

// OpenProbe checks the exact diagnostics of a mode-specific negative control.
func OpenProbe(t testing.TB, mode dbaccount.Mode, expected map[string]uint64) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	return open(t, testdb.RequireSafeDSN(t), mode, maps.Clone(expected))
}

// OpenFresh supplies an empty database for the first sign-in.
func OpenFresh(t testing.TB, install func(context.Context, *pgxpool.Pool) error) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	dsn := testdb.EmptyDSN(t)
	setup, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer setup.Close()
	if err = install(t.Context(), setup); err != nil {
		t.Fatal(err)
	}
	return open(t, dsn, dbaccount.Strict, nil)
}

// OpenPrepared opens a copy of an installation in the given mode, so that a
// test can compare the modes on equal data. It also returns a connection
// pool of the owner for the setup and the inspection of the copy.
func OpenPrepared(t testing.TB, installation *testdb.Prepared, mode dbaccount.Mode) (*pgxpool.Pool, *dbaccount.Switch, *pgxpool.Pool) {
	t.Helper()
	dsn := installation.DSN(t)
	owner, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	pool, sw := open(t, dsn, mode, nil)
	return pool, sw, owner
}

func open(t testing.TB, dsn string, mode dbaccount.Mode, expected map[string]uint64, observers ...pgx.QueryTracer) (*pgxpool.Pool, *dbaccount.Switch) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = testdb.PoolConns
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
