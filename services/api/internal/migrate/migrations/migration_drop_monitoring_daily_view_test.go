package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Installations that ran an older version have the view with its refresh
// policy, others never created it.
func TestMigration_DropMonitoringDailyView_WithAndWithoutView(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	files, err := filepath.Glob("*_drop_monitoring_daily_view.up.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files %v, %v", files, err)
	}
	up, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		string(up), // without the view
		`CREATE MATERIALIZED VIEW health_monitoring_daily WITH (timescaledb.continuous) AS
			SELECT user_id, time_bucket('1 day', ts) AS day, avg(heart_rate)::REAL AS heart_rate_avg
			FROM health_monitoring_samples GROUP BY user_id, time_bucket('1 day', ts) WITH NO DATA`,
		`SELECT add_continuous_aggregate_policy('health_monitoring_daily', start_offset => INTERVAL '30 days',
			end_offset => INTERVAL '1 hour', schedule_interval => INTERVAL '1 hour')`,
		`CALL refresh_continuous_aggregate('health_monitoring_daily', NULL, NULL)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	count := func() (views, jobs int) {
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM timescaledb_information.continuous_aggregates WHERE view_name = 'health_monitoring_daily'),
			       (SELECT count(*) FROM timescaledb_information.jobs WHERE proc_name = 'policy_refresh_continuous_aggregate')`).Scan(&views, &jobs); err != nil {
			t.Fatal(err)
		}
		return views, jobs
	}
	_, jobsBefore := count()
	tx, err := pool.Begin(ctx) // as the runner does
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if views, jobs := count(); views != 0 || jobs != jobsBefore-1 {
		t.Errorf("%d views, %d of %d refresh jobs left", views, jobs, jobsBefore)
	}
}
