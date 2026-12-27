package migrate

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Exercise the entire embedded upgrade path, including later migrations that
// do not belong to the request role chain. Each table must already hold data.
func TestTimeSeriesGrantsOnUpgrade(t *testing.T) {
	ctx := t.Context()
	db, err := database.New(ctx, testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureSchemaMigrations(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if strings.HasSuffix(m.name, "_time_series_read_grants.up.sql") {
			break
		}
		if err := applyPendingMigration(ctx, db.Pool, m); err != nil {
			t.Fatalf("apply %s: %v", m.name, err)
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	account := uuid.NewString()
	if _, err := tx.Exec(ctx, `WITH account AS (
		INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test') RETURNING id)
		INSERT INTO activities(user_id,sport_type,started_at) SELECT id,'running',now() FROM account`, account); err != nil {
		t.Fatal(err)
	}
	testdb.SeedSeries(t, tx, account, "2037-01-03")
	tables, _ := testdb.SeriesCatalog(t, tx)
	for _, table := range tables {
		if len(testdb.ChunkNames(t, tx, []string{table}, nil)) == 0 {
			t.Fatalf("expected a populated time series: %s", table)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	final, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer final.Rollback(ctx)
	testdb.CheckSeriesGrants(t, final)

	// A new partition can add foreign keys to an unrelated referencing
	// table. Its logical links and installed rules must stay unchanged.
	var series, roles, before []string
	const versions = "SELECT ARRAY(SELECT rel||':'||xmin::text FROM skadia_rules.applied ORDER BY rel)"
	if err := final.QueryRow(ctx, versions).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := final.QueryRow(ctx, `SELECT ARRAY(SELECT hypertable_name FROM timescaledb_information.hypertables
		WHERE hypertable_schema='public' ORDER BY 1), ARRAY(SELECT dbrole::text FROM skadia_rules.identities)`).Scan(&series, &roles); err != nil || len(series) < 6 || len(roles) == 0 {
		t.Fatalf("time series and roles: %v, %v, %v", series, roles, err)
	}
	chunks := make(map[string]int)
	for _, table := range series {
		chunks[table] = len(testdb.ChunkNames(t, final, []string{table}, nil))
	}
	const day = "2047-01-03"
	testdb.SeedSeries(t, final, account, day)
	if _, err := final.Exec(ctx, `INSERT INTO activity_streams(activity_id,time)
		SELECT id,$2::timestamptz FROM activities WHERE user_id=$1`, account, day); err != nil {
		t.Fatal(err)
	}
	if _, err := final.Exec(ctx, `INSERT INTO health_monitoring_samples(user_id,ts,heart_rate)
		VALUES($1,$2::timestamptz,71)`, account, day); err != nil {
		t.Fatal(err)
	}
	for table, n := range chunks {
		if len(testdb.ChunkNames(t, final, []string{table}, nil)) <= n {
			t.Fatalf("no new partition for %s", table)
		}
	}
	if got := testdb.SeriesGrantExceptions(t, final, series, roles); len(got) > 0 {
		t.Fatalf("direct grants: %v", got)
	}
	var changed []string
	if err := final.QueryRow(ctx, `SELECT ARRAY(SELECT rel FROM skadia_rules.class c
		FULL JOIN skadia_rules.applied a USING(rel)
		WHERE wanted IS DISTINCT FROM skadia_rules.wanted(c) OR actual IS DISTINCT FROM skadia_rules.actual(c))`).Scan(&changed); err != nil || len(changed) > 0 {
		t.Fatalf("rule state after partition creation: %v, %v", changed, err)
	}
	if err := final.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	var after []string
	if err := db.Pool.QueryRow(ctx, versions).Scan(&after); err != nil || !slices.Equal(before, after) {
		t.Fatalf("reinstalled rules after partition creation: %v", err)
	}
	execRuleSQL(t, db.Pool, `DO $$ DECLARE part regclass; BEGIN
        FOR part IN SELECT DISTINCT ON (inhparent) inhrelid::regclass FROM pg_inherits
            WHERE inhparent IN (SELECT rel::regclass FROM skadia_rules.class WHERE kind='series') LOOP
            EXECUTE format('GRANT SELECT ON %s TO PUBLIC,%I',part,skadia_db_role('skadia_account'));
        END LOOP;
    END $$`)
	warning := migrationWarnings(func() {
		if err := Run(ctx, db.Pool); err != nil {
			t.Fatal(err)
		}
	})
	t.Log(warning)
	if !strings.Contains(warning, "Removing direct access to time series partitions") {
		t.Fatal("expected a partition grant warning")
	}
	check, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Rollback(ctx)
	if got := testdb.SeriesGrantExceptions(t, check, series, roles); len(got) > 0 {
		t.Fatalf("partition rights after installation: %v", got)
	}
	t.Logf("%d series, %d roles, %d unchanged tables", len(series), len(roles), len(after))
}
