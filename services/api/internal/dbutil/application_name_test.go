package dbutil_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

func TestApplicationName(t *testing.T) {
	if got := dbutil.ApplicationName(nil); got != "" {
		t.Fatalf("no pool: %q", got)
	}
	for _, want := range []string{"", "skadia-api:worker-1"} {
		cfg, err := pgxpool.ParseConfig("postgres://user@127.0.0.1:1/db")
		if err != nil {
			t.Fatal(err)
		}
		if want != "" {
			cfg.ConnConfig.RuntimeParams["application_name"] = want
		}
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		if got := dbutil.ApplicationName(pool); got != want {
			t.Fatalf("name = %q, want %q", got, want)
		}
	}
}
