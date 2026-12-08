package osm

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestWithChildApplicationName(t *testing.T) {
	newPool := func(appName string) *pgxpool.Pool {
		t.Helper()
		cfg, err := pgxpool.ParseConfig("postgres://user@127.0.0.1:1/db")
		if err != nil {
			t.Fatalf("parse config: %v", err)
		}
		if appName != "" {
			cfg.ConnConfig.RuntimeParams["application_name"] = appName
		}
		pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
		if err != nil {
			t.Fatalf("new pool: %v", err)
		}
		t.Cleanup(pool.Close)
		return pool
	}

	base := []string{"PATH=/bin", "PGAPPNAME=stale"}

	named := (&Pipeline{Pool: newPool("skadia-api:worker-1")}).withChildApplicationName(slices.Clone(base))
	if got := getEnvVar(named, "PGAPPNAME"); got != "skadia-api:worker-1" {
		t.Fatalf("PGAPPNAME = %q, want the pool's application name", got)
	}

	unnamed := (&Pipeline{Pool: newPool("")}).withChildApplicationName(slices.Clone(base))
	if !slices.Equal(unnamed, base) {
		t.Fatalf("env changed for an unnamed pool: %v", unnamed)
	}

	if got := (&Pipeline{}).withChildApplicationName(slices.Clone(base)); !slices.Equal(got, base) {
		t.Fatalf("env changed without a pool: %v", got)
	}
}
