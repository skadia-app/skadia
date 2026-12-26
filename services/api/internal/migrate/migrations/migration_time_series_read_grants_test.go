package migrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const seriesTopic = "time_series_read_grants"

func TestMigration_TimeSeriesReadGrants_ColumnAccess(t *testing.T) {
	tx, _ := requestAccountScopeTx(t)
	testdb.CheckSeriesGrants(t, tx)
	tables, roles := testdb.SeriesCatalog(t, tx)
	reader := pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)}.Sanitize()
	requestAccountScopeExec(t, tx, "GRANT SELECT ON public.health_daily_summary TO "+reader)
	if len(testdb.SeriesGrantExceptions(t, tx, tables, roles)) == 0 {
		t.Fatal("expected a whole-table grant to be reported")
	}
}

func checkSeriesRequestReads(t *testing.T, tx pgx.Tx, accounts ...string) {
	t.Helper()
	for _, account := range accounts {
		requestAccountScopeExec(t, tx, `SELECT set_config('skadia.activity_detail_id',id::text,true) FROM activities WHERE user_id=$1`, account)
		testdb.SetRequestAccount(t, tx, account)
		liftReadsTrue(t, tx, `SELECT count(*)=1 AND bool_and(user_id=$1) FROM segment_efforts`, account)
		requestAccountScopeExec(t, tx, "RESET ROLE")
	}
}

func checkSeriesReads(t *testing.T, tx pgx.Tx, tables []string, want int, accounts ...string) {
	t.Helper()
	for _, account := range accounts {
		requestAccountScopeExec(t, tx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.sql_agent_areas','activities,health',true)`, account)
		for _, base := range []string{dbrole.Readonly, dbrole.SQLAgent} {
			role := pgx.Identifier{dbrole.ForDatabase(base, tx.Conn().Config().Database)}.Sanitize()
			requestAccountScopeExec(t, tx, "SET LOCAL ROLE "+role)
			for _, table := range tables {
				if table == "health_hrv_night_values" && base == dbrole.SQLAgent {
					continue
				}
				var n, foreign int
				sql := "SELECT count(*), count(*) FILTER(WHERE user_id IS DISTINCT FROM $1) FROM (SELECT * FROM public." + pgx.Identifier{table}.Sanitize() + ") s"
				if err := tx.QueryRow(t.Context(), sql, account).Scan(&n, &foreign); err != nil || n != want || foreign != 0 {
					t.Fatalf("%s/%s rows=%d foreign=%d want=%d (%v)", base, table, n, foreign, want, err)
				}
			}
			requestAccountScopeExec(t, tx, "RESET ROLE")
		}
	}
}

func TestMigration_TimeSeriesReadGrants_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, seriesTopic)
	tx, _ := requestAccountScopeTx(t)
	tables, roles := testdb.SeriesCatalog(t, tx)
	requestAccountScopeExec(t, tx, down)
	a, b := requestAccountScopeAccounts(t, tx)
	for _, account := range []string{a, b} {
		testdb.SeedSeries(t, tx, account, "2037-01-03")
	}
	requestAccountScopeExec(t, tx, "SET CONSTRAINTS ALL IMMEDIATE")
	existing := requestChunks(t, tx, tables)
	if len(existing) < 4 || len(testdb.ChunkNames(t, tx, tables, roles)) == 0 {
		t.Fatal("expected a populated predecessor")
	}
	for _, role := range roles {
		recipient := pgx.Identifier{role}.Sanitize()
		requestAccountScopeExec(t, tx, "GRANT INSERT, UPDATE(user_id) ON "+existing[0]+" TO "+recipient)
	}
	checkSeriesReads(t, tx, tables, 1, a, b, a)
	before := requestAccountScopeState(t, tx, true)
	user := pgx.Identifier{"Synthetic.Owner " + uuid.NewString()[:8]}.Sanitize()
	requestAccountScopeExec(t, tx, "CREATE ROLE "+user+" NOLOGIN SUPERUSER")
	requestAccountScopeExec(t, tx, "SET LOCAL ROLE "+user)
	requestAccountScopeExec(t, tx, up)
	requestAccountScopeExec(t, tx, down)
	if requestAccountScopeState(t, tx, true) != before {
		t.Fatal("rollback changed table or column grants")
	}
	requestAccountScopeExec(t, tx, up)
	requestAccountScopeExec(t, tx, "RESET ROLE")
	checkSeriesReads(t, tx, tables, 1, a, b, a)
	for _, account := range []string{a, b} {
		testdb.SeedSeries(t, tx, account, "2041-01-03")
	}
	checkSeriesReads(t, tx, tables, 2, a, b, a)
	children := requestChunks(t, tx, tables)
	if len(children) < len(existing)+4 {
		t.Fatalf("expected new time partitions: %v", children)
	}
	if got := testdb.SeriesGrantExceptions(t, tx, tables, roles); len(got) != 0 {
		t.Fatalf("unexpected grants: %v", got)
	}
	for _, role := range roles {
		requestAccountScopeExec(t, tx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize())
		for _, child := range children {
			err := routeRequestReadsAttempt(t, tx, "SELECT user_id FROM "+child+" LIMIT 0")
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
				t.Fatalf("%s on %s: %v", role, child, err)
			}
		}
		requestAccountScopeExec(t, tx, "RESET ROLE")
	}
	tile := pgx.Identifier{dbrole.ForDatabase(dbrole.Tiles, tx.Conn().Config().Database)}.Sanitize()
	requestAccountScopeExec(t, tx, "GRANT SELECT(user_id) ON segment_efforts TO "+tile)
	if len(testdb.SeriesGrantExceptions(t, tx, tables, roles)) == 0 {
		t.Fatal("expected a grant on populated time series to be reported")
	}
	requestAccountScopeExec(t, tx, "REVOKE SELECT(user_id) ON segment_efforts FROM "+tile)
	testdb.CheckSeriesGrants(t, tx)
	requestAccountScopeExec(t, tx, "GRANT SELECT(user_id) ON "+children[0]+" TO PUBLIC")
	if len(testdb.SeriesGrantExceptions(t, tx, tables, roles)) == 0 {
		t.Fatal("expected a partition column grant to be reported")
	}
}

func requireSeriesHint(t *testing.T, err error, want string) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Fatal(err)
	}
	if !strings.Contains(pgErr.Hint, want) {
		t.Fatalf("expected remedy %q, got %q", want, pgErr.Hint)
	}
}

func TestMigration_TimeSeriesReadGrants_RefusesChanges(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, seriesTopic)
	for _, tc := range []struct {
		name, change, hint string
		rollback           bool
	}{
		{"direct", "GRANT INSERT ON health_daily_summary TO %s", "Revoke the direct INSERT grant from", false},
		{"public", "GRANT SELECT ON health_daily_summary TO PUBLIC", "Revoke the SELECT grant from PUBLIC", false},
		{"inherited", "GRANT SELECT ON health_daily_summary TO %s", "End membership in %s", false},
		{"read all", "GRANT pg_read_all_data TO %s", "End membership in pg_read_all_data", false},
		{"write all", "GRANT pg_write_all_data TO %s", "End membership in pg_write_all_data", false},
		{"maintain", "GRANT pg_maintain TO %s", "End membership in pg_maintain", false},
		{"withdrawn", "REVOKE SELECT ON health_daily_summary FROM %s", "", false},
		{"individual", "GRANT SELECT(calendar_date) ON health_daily_summary TO %s", "", false},
		{"edited", "REVOKE SELECT(calendar_date) ON health_daily_summary FROM %s", "", true},
		{"later column", "ALTER TABLE health_daily_summary ADD COLUMN synthetic_later int", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, _ := requestAccountScopeTx(t)
			reader := pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)}.Sanitize()
			target := reader
			if tc.name == "inherited" {
				target = pgx.Identifier{"Synthetic.Group " + uuid.NewString()[:8]}.Sanitize()
				requestAccountScopeExec(t, tx, "CREATE ROLE "+target+" NOLOGIN")
				requestAccountScopeExec(t, tx, "GRANT "+target+" TO "+reader)
			}
			sql := down
			if !tc.rollback {
				requestAccountScopeExec(t, tx, down)
				sql = up
			}
			requestAccountScopeExec(t, tx, strings.ReplaceAll(tc.change, "%s", target))
			before := requestAccountScopeState(t, tx, true)
			err := routeRequestReadsAttempt(t, tx, sql)
			requireRouteRefusal(t, err, "Cannot ", tc.change)
			if tc.hint != "" {
				requireSeriesHint(t, err, strings.ReplaceAll(tc.hint, "%s", target))
			}
			if requestAccountScopeState(t, tx, true) != before {
				t.Fatal("refusal changed grants")
			}
		})
	}
}

func TestMigration_TimeSeriesReadGrants_PartitionGrantChecks(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, seriesTopic)
	for _, scope := range []string{"PUBLIC", "inherited"} {
		t.Run(scope, func(t *testing.T) {
			tx, _ := requestAccountScopeTx(t)
			requestAccountScopeExec(t, tx, down)
			a, _ := requestAccountScopeAccounts(t, tx)
			testdb.SeedSeries(t, tx, a, "2037-01-03")
			requestAccountScopeExec(t, tx, "SET CONSTRAINTS ALL IMMEDIATE")
			children := requestChunks(t, tx, []string{"segment_efforts"})
			if len(children) == 0 {
				t.Fatal("expected a time partition")
			}
			target := scope
			if scope == "inherited" {
				target = pgx.Identifier{"Synthetic.Reader " + uuid.NewString()[:8]}.Sanitize()
				requestAccountScopeExec(t, tx, "CREATE ROLE "+target+" NOLOGIN")
				reader := pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)}.Sanitize()
				requestAccountScopeExec(t, tx, "GRANT "+target+" TO "+reader)
			}
			requestAccountScopeExec(t, tx, "GRANT SELECT(user_id) ON "+children[0]+" TO "+target)
			err := routeRequestReadsAttempt(t, tx, up)
			requireRouteRefusal(t, err, "Cannot confirm time series grants", scope)
			if scope == "PUBLIC" {
				requireSeriesHint(t, err, "Revoke the SELECT grant from PUBLIC")
			} else {
				requireSeriesHint(t, err, "End membership in "+target)
			}
			requestAccountScopeExec(t, tx, "REVOKE SELECT(user_id) ON "+children[0]+" FROM "+target)
			requestAccountScopeExec(t, tx, up)
		})
	}
}
