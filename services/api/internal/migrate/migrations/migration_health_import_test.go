package migrations_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Exercise both directions in a transaction so even a failed check leaves
// the test database at the current schema.
func checkHealthMigration(t *testing.T, name, probe string) {
	t.Helper()
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if name == "health_hrv_days" {
		rollBackLaterRequestMigrations(t, tx, healthRequestTopic)
	}
	check := func(want bool) {
		t.Helper()
		var got bool
		if err := tx.QueryRow(ctx, probe).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: applied=%v, want %v (%v)", name, got, want, err)
		}
	}
	check(true)
	for _, direction := range []string{"down", "up"} {
		matches, err := filepath.Glob("*_" + name + "." + direction + ".sql")
		if err != nil || len(matches) != 1 {
			t.Fatalf("migration files %v: %v", matches, err)
		}
		sql, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", matches[0], err)
		}
		check(direction == "up")
	}
}

func TestMigration_HealthHRVDays_RoundTrip(t *testing.T) {
	checkHealthMigration(t, "health_hrv_days", `SELECT to_regprocedure('health_hrv_days(uuid,date,date,text,timestamptz)') IS NOT NULL
	    AND bool_and(c.relrowsecurity
	        AND has_table_privilege(skadia_db_role('skadia_readonly'), c.oid, 'SELECT')
	        AND EXISTS (SELECT FROM pg_policy p WHERE p.polrelid = c.oid AND p.polname = 'user_isolation_direct'))
	    FROM pg_class c WHERE c.oid IN ('health_readiness_scores'::regclass, 'health_hrv_night_values'::regclass)`)
}

func TestMigration_HealthSleepSeconds_RoundTrip(t *testing.T) {
	checkHealthMigration(t, "health_sleep_seconds", `SELECT to_regprocedure('health_sleep_seconds(integer,integer,integer,timestamptz,timestamptz)') IS NOT NULL`)
}

func TestMigration_HealthMetricProvenance_RoundTrip(t *testing.T) {
	checkHealthMigration(t, "health_metric_provenance", `SELECT to_regprocedure('merge_health_metrics(jsonb,jsonb)') IS NOT NULL AND count(*)=10 FROM information_schema.columns WHERE table_schema='public' AND table_name LIKE 'health_%' AND column_name='metric_meta' AND data_type='jsonb'`)
}
