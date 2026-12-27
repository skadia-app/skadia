package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// sqlAreaSamples names one table with sample rows per data area. The tables
// with rows of two areas are here with the area that decides them.
var sqlAreaSamples = []struct {
	area  ReadScope
	table string
}{
	{ScopeActivities, "activities"},
	{ScopeActivities, "activity_tags"},
	{ScopeHealth, "health_daily_summary"},
	{ScopeGear, "gear"},
	{ScopeGear, "activity_gear_assignments"},
	{ScopePhotos, "activity_photos"},
	{ScopeTags, "tags"},
	{ScopeRoutes, "planned_routes"},
}

// seedSQLAreas gives a new user one row in every sample table.
func seedSQLAreas(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	userID, activity, gear, tag := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	name := "sql-areas-" + userID
	for _, insert := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $3, 'test')`, []any{userID, name, name + "@example.test"}},
		{`INSERT INTO activities (id, user_id, sport_type, title, started_at) VALUES ($1, $2, 'hiking', 'Synthetic', now())`, []any{activity, userID}},
		{`INSERT INTO tags (id, user_id, name) VALUES ($1, $2, 'Synthetic tag')`, []any{tag, userID}},
		{`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, []any{activity, tag}},
		{`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Synthetic bike', 'bike', 'bike')`, []any{gear, userID}},
		{`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id) VALUES ($1, $2, $3)`, []any{userID, activity, gear}},
		{`INSERT INTO health_daily_summary (user_id, calendar_date, source_type, resting_heart_rate) VALUES ($1, '2026-05-04', 'garmin', 54)`, []any{userID}},
		{`INSERT INTO activity_photos (user_id, activity_id, original_filename, content_type, file_size_bytes) VALUES ($1, $2, 'synthetic.jpg', 'image/jpeg', 123)`, []any{userID, activity}},
		{`INSERT INTO planned_routes (user_id, name, sport_type, profile, geometry, waypoints, segments)
			VALUES ($1, 'Synthetic route', 'hiking', 'hiking-mountain', ST_GeomFromText('LINESTRING(7 47, 7.1 47.1)', 4326), '[]', '[]')`, []any{userID}},
	} {
		if _, err := tx.Exec(t.Context(), insert.sql, insert.args...); err != nil {
			t.Fatalf("%s: %v", insert.sql, err)
		}
	}
	return userID
}

// countAsSQLAgent reads a table the way ExecuteSQL does: both settings first,
// then the switch to the role. A nil setting leaves the areas unset.
func countAsSQLAgent(t *testing.T, tx pgx.Tx, userID, table string, areas *string) int {
	t.Helper()
	ctx := t.Context()
	nested, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := nested.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := nested.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
		t.Fatal(err)
	}
	if areas != nil {
		if _, err := nested.Exec(ctx, `SELECT set_config('app.sql_agent_areas', $1, true)`, *areas); err != nil {
			t.Fatal(err)
		}
	}
	role := dbrole.ForDatabase(dbrole.SQLAgent, tx.Conn().Config().Database)
	if _, err := nested.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := nested.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return n
}

func areasWithout(area ReadScope) string {
	return sqlAreaSetting(slices.DeleteFunc(slices.Clone(everyArea), func(a ReadScope) bool { return a == area }))
}

func TestSQLAgentAreasLimitRows(t *testing.T) {
	db := openSQLAgentTestDB(t)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	userID := seedSQLAreas(t, tx)
	all := sqlAreaSetting(everyArea)

	for _, sample := range sqlAreaSamples {
		if area, _ := SQLTableArea(sample.table); area != sample.area {
			t.Errorf("%s belongs to %s, want %s", sample.table, area, sample.area)
		}
		only, without := string(sample.area), areasWithout(sample.area)
		if n := countAsSQLAgent(t, tx, userID, sample.table, &all); n != 1 {
			t.Errorf("%s with every area: %d rows, want 1", sample.table, n)
		}
		if n := countAsSQLAgent(t, tx, userID, sample.table, &only); n != 1 {
			t.Errorf("%s with %s alone: %d rows, want 1", sample.table, only, n)
		}
		if n := countAsSQLAgent(t, tx, userID, sample.table, &without); n != 0 {
			t.Errorf("%s without %s: %d rows, want 0", sample.table, sample.area, n)
		}
	}
	// Only the sample tables have rows here. For the others this shows that they
	// can be read without an error; TestSQLAgentAreaPolicies checks their policy.
	empty := ""
	for table := range sqlTableAreas {
		for name, setting := range map[string]*string{"unset": nil, "empty": &empty} {
			if n := countAsSQLAgent(t, tx, userID, table, setting); n != 0 {
				t.Errorf("%s with %s areas: %d rows, want 0", table, name, n)
			}
		}
	}

	// Without the policy the same read returns the row, so it is the policy
	// that holds it back.
	for _, sample := range sqlAreaSamples {
		if _, err := tx.Exec(t.Context(), fmt.Sprintf("DROP POLICY %s ON public.%s", pgx.Identifier{"sql_agent_area_" + string(sample.area)}.Sanitize(), pgx.Identifier{sample.table}.Sanitize())); err != nil {
			t.Fatal(err)
		}
		without := areasWithout(sample.area)
		if n := countAsSQLAgent(t, tx, userID, sample.table, &without); n != 1 {
			t.Errorf("%s without its policy: %d rows, want 1", sample.table, n)
		}
	}
}

func TestExecuteSQLReadsOnlyGivenAreas(t *testing.T) {
	db := openSQLAgentTestDB(t)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	userID := seedSQLAreas(t, tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM health_daily_summary WHERE user_id = $1`, `DELETE FROM planned_routes WHERE user_id = $1`, `DELETE FROM users WHERE id = $1`} {
			if _, err := db.Pool.Exec(context.Background(), sql, userID); err != nil {
				t.Error(err)
			}
		}
	})
	sqlAgent := NewSQLAgent(db)
	for _, tc := range []struct {
		query string
		areas []ReadScope
		want  int
	}{
		{"SELECT resting_heart_rate FROM health_daily_summary", []ReadScope{ScopeHealth}, 1},
		{"SELECT resting_heart_rate FROM health_daily_summary", []ReadScope{ScopeActivities, ScopeGear}, 0},
		{"SELECT resting_heart_rate FROM health_daily_summary", nil, 0},
		{"SELECT a.title FROM activities a JOIN activity_photos p ON p.activity_id = a.id", []ReadScope{ScopeActivities, ScopePhotos}, 1},
		{"SELECT a.title FROM activities a JOIN activity_photos p ON p.activity_id = a.id", []ReadScope{ScopeActivities}, 0},
		// Options, rights and unknown names never reach the setting.
		{"SELECT name FROM gear", []ReadScope{ScopeSQL, ScopePublic, "invented,gear"}, 0},
	} {
		rows, _, err := sqlAgent.ExecuteSQL(t.Context(), tc.query, userID, tc.areas, 10)
		if err != nil || len(rows) != tc.want {
			t.Errorf("%s with %v: %d rows, %v; want %d", tc.query, tc.areas, len(rows), err, tc.want)
		}
	}
	for _, query := range []string{
		"SET app.sql_agent_areas = 'health'",
		"SELECT set_config('app.sql_agent_areas', 'health', true)",
		"SELECT 1; SET LOCAL app.sql_agent_areas = 'health'",
	} {
		if _, _, err := sqlAgent.ExecuteSQL(t.Context(), query, userID, nil, 10); err == nil {
			t.Errorf("%s was accepted", query)
		}
	}
}

// TestSQLAgentAreaPolicies compares the policies in the database with
// sqlTableAreas, table by table.
func TestSQLAgentAreaPolicies(t *testing.T) {
	db := openSQLAgentTestDB(t)
	type policy struct{ name, roles, qual string }
	restrictive, binding := map[string][]policy{}, map[string][]policy{}
	rows, err := db.Pool.Query(t.Context(), `
		SELECT tablename, policyname, permissive = 'RESTRICTIVE', cmd, array_to_string(roles, ','), COALESCE(qual, '')
		FROM pg_policies
		WHERE schemaname = 'public' AND public.skadia_db_role('skadia_sql_agent') = ANY(roles)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, command string
		var p policy
		var narrow bool
		if err := rows.Scan(&table, &p.name, &narrow, &command, &p.roles, &p.qual); err != nil {
			t.Fatal(err)
		}
		if command != "SELECT" {
			t.Errorf("%s: policy %s of the SQL agent role is for %s", table, p.name, command)
		}
		if narrow {
			restrictive[table] = append(restrictive[table], p)
		} else {
			binding[table] = append(binding[table], p)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	role := dbrole.ForDatabase(dbrole.SQLAgent, db.Pool.Config().ConnConfig.Database)
	guarded := 0
	for table := range TableWhitelist {
		area, personal := SQLTableArea(table)
		if personal == strings.HasPrefix(table, "osm_") {
			t.Errorf("%s: has a data area = %t", table, personal)
		}
		if !personal {
			if len(restrictive[table]) != 0 {
				t.Errorf("%s holds public data and has area policies %v", table, restrictive[table])
			}
			continue
		}
		guarded++
		if len(restrictive[table]) != 1 {
			t.Errorf("%s has %d area policies, want 1", table, len(restrictive[table]))
			continue
		}
		p := restrictive[table][0]
		if p.name != "sql_agent_area_"+string(area) || p.roles != role ||
			!strings.Contains(p.qual, "'"+string(area)+"'::text = ANY") || !strings.Contains(p.qual, "app.sql_agent_areas") ||
			!strings.Contains(p.qual, "skadia_db_role('skadia_sql_agent'") {
			t.Errorf("%s: policy %+v does not match area %s", table, p, area)
		}
		// Reading a table through one of another area would tie both rights
		// together.
		for _, p := range binding[table] {
			for other, otherArea := range sqlTableAreas {
				if otherArea != area && strings.Contains(p.qual, "FROM "+other+" ") || otherArea != area && strings.Contains(p.qual, "FROM "+other+"\n") {
					t.Errorf("%s is bound to the user through %s of area %s", table, other, otherArea)
				}
			}
		}
	}
	if guarded != 34 || len(sqlTableAreas) != guarded || len(restrictive) != guarded {
		t.Errorf("%d tables with an area, %d entries, %d guarded tables; want 34 each", guarded, len(sqlTableAreas), len(restrictive))
	}
	for _, base := range []string{dbrole.Readonly, dbrole.SQLAgent} {
		var allowed, explicit bool
		if err := db.Pool.QueryRow(t.Context(), `
			SELECT has_function_privilege(public.skadia_db_role($1), 'public.skadia_db_role(text,text)', 'EXECUTE'),
			       EXISTS (SELECT 1 FROM pg_proc p, aclexplode(p.proacl) a
			               WHERE p.oid = 'public.skadia_db_role(text,text)'::regprocedure
			                 AND a.grantee = public.skadia_db_role($1)::regrole AND a.privilege_type = 'EXECUTE')`, base).Scan(&allowed, &explicit); err != nil || !allowed || !explicit {
			t.Errorf("%s may execute skadia_db_role = %t, by its own grant = %t (%v)", base, allowed, explicit, err)
		}
	}
}

// TestReadonlyPoolIgnoresSQLAreas reads as the readonly role, which inherits
// the policies of the SQL agent role.
func TestReadonlyPoolIgnoresSQLAreas(t *testing.T) {
	db := openSQLAgentTestDB(t)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	userID := seedSQLAreas(t, tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM health_daily_summary WHERE user_id = $1`, `DELETE FROM planned_routes WHERE user_id = $1`, `DELETE FROM users WHERE id = $1`} {
			_, _ = db.Pool.Exec(context.Background(), sql, userID)
		}
	})
	readonly, err := testdb.OpenReadonly(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Rollback(context.Background())
	var role string
	if err := readonly.QueryRow(t.Context(), `SELECT current_user, set_config('app.current_user_id', $1, true)`, userID).Scan(&role, new(string)); err != nil {
		t.Fatal(err)
	}
	if want := dbrole.ForDatabase(dbrole.Readonly, readonly.Conn().Config().Database); role != want {
		t.Fatalf("reading as %s, want %s", role, want)
	}
	for _, sample := range sqlAreaSamples {
		var n int
		if err := readonly.QueryRow(t.Context(), "SELECT count(*) FROM "+pgx.Identifier{sample.table}.Sanitize()).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s as readonly: %d rows, %v; want 1", sample.table, n, err)
		}
	}
}

// TestDistinctOverManyChunks plans SELECT DISTINCT over a hypertable with many
// chunks. A policy condition that names no column of the table rules out the
// skip scan for the SQL agent role and for the readonly role that inherits it;
// TimescaleDB 2.25 and 2.26, which existing installations can still run, even
// fail to plan the query.
func TestDistinctOverManyChunks(t *testing.T) {
	db := openSQLAgentTestDB(t)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	skipScan := func() (bool, error) {
		t.Helper()
		rows, err := tx.Query(t.Context(), `EXPLAIN SELECT DISTINCT activity_id FROM segment_efforts`)
		if err != nil {
			return false, err
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		return strings.Contains(strings.Join(plan, "\n"), "SkipScan"), err
	}
	rider, activity, segment, version := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users (id, username, email) VALUES ($1::uuid, $1::text, $1::text || '@example.test')`, rider)
	exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', now())`, activity, rider)
	exec(`INSERT INTO segments (id, name, created_by, visibility) VALUES ($1, 'Synthetic climb', $2, 'public')`, segment, rider)
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(1 1,1.01 1.01)', 4326), CURRENT_DATE)`, version, segment)
	exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s)
		SELECT $1, $2, $3, $4, now() - (n % 20) * interval '7 days' - n * interval '1 minute', 100 FROM generate_series(1, 4000) AS n`,
		segment, version, activity, rider)
	exec(`ANALYZE segment_efforts`)
	exec(`SELECT set_config('app.current_user_id', $1, true), set_config('app.sql_agent_areas', 'activities', true)`, rider)
	for _, base := range []string{dbrole.SQLAgent, dbrole.Readonly} {
		exec(`SET LOCAL ROLE ` + pgx.Identifier{dbrole.ForDatabase(base, tx.Conn().Config().Database)}.Sanitize())
		for _, column := range []string{"activity_id", "segment_id", "user_id"} {
			var n int
			if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM (SELECT DISTINCT `+column+` FROM segment_efforts) AS ids`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s, %s: %d rows, %v; want 1", base, column, n, err)
			}
		}
		if used, err := skipScan(); err != nil || !used {
			t.Fatalf("%s: skip scan = %t, %v; want true", base, used, err)
		}
		exec(`RESET ROLE`)
	}

	// Without the column the same rows are not read with a skip scan.
	exec(`DO $$ BEGIN EXECUTE format('ALTER POLICY sql_agent_area_activities ON segment_efforts USING ((SELECT current_user <> %L))', public.skadia_db_role('skadia_sql_agent')); END $$`)
	exec(`SET LOCAL ROLE ` + pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)}.Sanitize())
	if used, err := skipScan(); used || err != nil && !strings.Contains(err.Error(), "SkipScan") {
		t.Fatalf("condition without a column: skip scan = %t, %v; want false", used, err)
	}
}
