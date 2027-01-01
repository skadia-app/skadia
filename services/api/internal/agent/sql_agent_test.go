package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

func TestValidateSQLRejectsUnsafeQueries(t *testing.T) {
	tests := []string{
		"SELECT * FROM pg_catalog.pg_tables",
		"SELECT * FROM users",
		"SELECT * FROM activities a, users u",
		"SELECT * FROM activity_streams",
		"SELECT count(*) FROM analytics_cache",
		"SELECT * FROM segment_versions",
		"SELECT * FROM gear_documents",
		"SELECT * FROM background_jobs",
		"SELECT * FROM object_access_scopes",
		"SELECT * FROM object_access_grants",
		"SELECT * FROM activity_tracks",
		"SELECT 1; SELECT 2",
		"SELECT * FROM activities WHERE user_id = '00000000-0000-0000-0000-000000000000'",
		"SELECT current_user",
		"SELECT current_catalog FROM activities",
		"SELECT current_schema FROM activities",
		"SELECT current_setting('app.current_user_id')",
		"SELECT 1+current_setting('app.current_user_id')",
		"SELECT current_setting('skadia.skip_system_modifier_tag_sync', true)",
		"SELECT set_config('app.current_user_id', '00000000-0000-0000-0000-000000000000', true)",
		"SELECT pg_advisory_lock(42)",
		"SELECT pg_try_advisory_xact_lock(42)",
		"SELECT pg_ls_dir('.')",
		"SELECT pg_stat_file('postgresql.conf')",
		"SELECT pg_read_binary_file('postgresql.conf')",
		"SELECT query_to_xml('SELECT * FROM users', true, true, '')",
		"SELECT table_to_xml('users', true, true, '')",
		"SELECT database_to_xml(true, true, '')",
		"SELECT schema_to_xml('public', true, true, '')",
		"SELECT cursor_to_xml('c', 1, true, true, '')",
		"SELECT query_to_xml_and_xmlschema('SELECT 1', true, true, '')",
		"SELECT dblink('dbname=skadia', 'SELECT 1')",
		"SELECT skadia_current_user_can_view_access_scope('00000000-0000-0000-0000-000000000000'::uuid)",
		"SELECT skadia_accounts_with_visible_segments()",
		"SELECT * FROM skadia_accounts_with_visible_segments()",
		"SELECT nextval('activities_id_seq')",
		"SELECT currval('activities_id_seq')",
		"SELECT lo_create(1234)",
		"SELECT lo_unlink(1234)",
		"SET LOCAL app.current_user_id = '00000000-0000-0000-0000-000000000000'",
		"RESET app.current_user_id",
		"SHOW app.current_user_id",
		"SELECT * FROM activities WHERE id = $1",
		"INSERT INTO activities (id) VALUES ('00000000-0000-0000-0000-000000000000')",
		"UPDATE activities SET title = 'x'",
		"WITH changed AS (UPDATE activities SET title = 'x' RETURNING id) SELECT id FROM changed",
		"WITH deleted AS (DELETE FROM activities RETURNING id) SELECT id FROM deleted",
		// C1-C6 bypass vectors
		`SELECT a$$ FROM activities; SELECT * FROM activity_streams -- $$`,
		`SELECT E'foo\'bar'; SELECT * FROM activity_streams`,
		`SELECT * FROM"activity_streams"`,
		`SELECT "--" FROM activity_streams`,
		`WITH activity_streams AS (SELECT * FROM activity_streams) SELECT * FROM activity_streams`,
		`WITH RECURSIVE activity_streams AS (SELECT * FROM activity_streams UNION ALL SELECT * FROM activity_streams WHERE false) SELECT * FROM activity_streams`,
		`SELECT * FROM (activity_streams CROSS JOIN activities)`,
		`SELECT * FROM ((activity_streams JOIN activities ON true) CROSS JOIN gear)`,
		`SELECT * FROM (TABLE activity_streams) x`,
		`SELECT id FROM activities UNION TABLE activity_streams`,
		`SELECT 'unterminated FROM activities`,
		`SELECT "unterminated FROM activities`,
		`SELECT $tag$unterminated`,
		// Critic C1-C4 & H1 bypass vectors
		`SELECT U&"set\005fconfig"('app.current_user_id','00000000-0000-0000-0000-000000000000',true)`,
		`SELECT u&"set\005fconfig"('role','none',true)`,
		`SELECT "set_config"('role','none',true)`,
		`SELECT pg_catalog.set_config('role','none',true)`,
		`SELECT (SELECT count(*) FROM ts_stat('select to_tsvector(set_config(''app.current_user_id'',''00000000-0000-0000-0000-000000000000'',true))')), (SELECT count(*) FROM activities)`,
		`SELECT ts_rewrite(to_tsvector('a'), 'SELECT ''a''::tsquery, ''b''::tsquery')`,
		"SELECT 1 --x\r, set_config('app.current_user_id','00000000-0000-0000-0000-000000000000',true), (SELECT count(*) FROM activities)",
		`WITH "USERS" AS (SELECT 1) SELECT * FROM users`,
		"WITH activity_trac\u212As AS (SELECT 1) SELECT * FROM activity_tracks",
		`SELECT * FROM "ACTIVITIES"`,
		// Arguments and table functions must not hide a source.
		`SELECT EXTRACT(YEAR FROM (SELECT created_at FROM users LIMIT 1))`,
		`SELECT TRIM(a FROM b FROM users)`,
		`SELECT EXTRACT(SELECT 1 FROM users)`,
		`SELECT x. trim FROM users`,
		`SELECT * FROM generate_series(1, 2) n, users`,
		`SELECT * FROM unnest(ARRAY(SELECT id FROM users)) u`,
		`SELECT * FROM (unnest(ARRAY[1]) u CROSS JOIN activity_streams)`,
		`SELECT * FROM unnest(ARRAY[1]) WITH ORDINALITY AS u JOIN users ON true`,
		`SELECT * FROM ROWS FROM (generate_series(1, 2), unnest(ARRAY[1]))`,
		`SELECT * FROM generate_series`,
		`SELECT * FROM "generate_series"(1, 2)`,
		`SELECT * FROM public.generate_series(1, 2)`,
		`SELECT * FROM json_array_elements('[1]')`,
		`SELECT * FROM generate_subscripts(ARRAY[1], 1)`,
		`SELECT * FROM generate_series(1, (SELECT count(*) FROM pg_ls_dir('.')))`,
	}
	for _, sql := range tests {
		t.Run(sql, func(t *testing.T) {
			if err := ValidateSQL(sql); err == nil {
				t.Fatal("ValidateSQL returned nil, want error")
			}
		})
	}
}

func TestSQLDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		err    error
		code   string
		counts bool
	}{
		{ValidateSQL("SELECT * FROM unknown_private_source"), "sql_source", true},
		{ValidateSQL("SELECT * FROM users"), "sql_source", true},
		{ValidateSQL("SELECT * FROM information_schema.columns"), "sql_catalog", true},
		{ValidateSQL("SELECT * FROM pg_catalog.pg_tables"), "sql_catalog", true},
		{ValidateSQL("SELECT * FROM _timescaledb_internal.activities"), "sql_catalog", true},
		{ValidateSQL(`SELECT * FROM "_TiMeScAlEdB_Catalog"."activities"`), "sql_catalog", true},
		{ValidateSQL("WITH x AS (SELECT * FROM _timescaledb_config.activities) SELECT * FROM x"), "sql_catalog", true},
		{ValidateSQL("SELECT _timescaledb_functions.example()"), "sql_catalog", true},
		{ValidateSQL("SELECT * FROM _timescaledb_cache.activities"), "sql_catalog", true},
		{ValidateSQL("SELECT 1;"), "sql_statement", true},
		{ValidateSQL("SELECT 1; SELECT 2"), "sql_statement", true},
		{ValidateSQL("SELECT (1"), "sql_statement", true},
		{ValidateSQL("UPDATE activities SET title = 'private'"), "sql_operation", true},
		{ValidateSQL("SELECT * FROM activities WHERE user_id = 'private'"), "sql_operation", true},
		{ValidateSQL("SELECT current_setting('private')"), "sql_operation", true},
		{sqlQueryError(&pgconn.PgError{Code: "42P01", Message: "private"}), "sql_source", true},
		{sqlQueryError(&pgconn.PgError{Code: "42703", Message: "private"}), "sql_field", true},
		{sqlQueryError(&pgconn.PgError{Code: "42803", Message: "private"}), "sql_grouping", true},
		{sqlQueryError(&pgconn.PgError{Code: "42601", Message: "private"}), "sql_statement", true},
		{sqlQueryError(&pgconn.PgError{Code: "57014"}), "timeout", false},
		{context.DeadlineExceeded, "timeout", false},
		{context.Canceled, "", false},
		{ErrReadAuditConflict, "", false},
		{errors.New("syntax error at private"), "", false},
		{sqlQueryError(&pgconn.PgError{Code: "08006"}), "", false},
		{sqlQueryError(&pgconn.PgError{Code: "42501"}), "", false},
		// A database error from audit storage or role setup is not a query error.
		{&pgconn.PgError{Code: "42P01"}, "", false},
	} {
		code, hint, counts := SQLDiagnostic(fmt.Errorf("private: %w", tc.err))
		if code != tc.code || counts != tc.counts || (hint == "") != (code == "") ||
			strings.Contains(hint, "private") || strings.Contains(hint, "users") {
			t.Errorf("%v: got (%q, %q, %v), want (%q, safe hint, %v)", tc.err, code, hint, counts, tc.code, tc.counts)
		}
		if code == "sql_statement" && !strings.Contains(hint, "without a trailing semicolon") {
			t.Errorf("missing statement guidance: %q", hint)
		}
	}
}

func TestTableWhitelistExcludesKnownUnscopedTables(t *testing.T) {
	for _, table := range []string{
		"segment_versions",
		"activity_streams",
		"analytics_cache",
		"activity_lift_candidates",
		"users",
		"gear_documents",
		"background_jobs",
		"object_access_scopes",
		"object_access_grants",
		"activity_tracks",
		// Value plausibility internals: a cache keyed by a hash of the
		// check inputs and two work queues (re-checks, source transitions).
		// None holds an answer; the decisions table (whitelisted) does.
		"activity_value_check_cache",
		"activity_derived_recompute_queue",
		"activity_value_transitions",
		// Would tell that a rider just changed a privacy zone.
		"segment_effort_zone_checks",
		"privacy_track_refreshes",
		// The user's configuration of the check (device value rules), not
		// data an answer evaluates.
		"device_value_rules",
	} {
		if TableWhitelist[table] {
			t.Fatalf("TableWhitelist[%q] = true, want false", table)
		}
	}
}

func TestTableWhitelistExcludesUngrantedOSMTables(t *testing.T) {
	for _, table := range []string{"osm_lifts", "osm_waterways", "osm_waters", "osm_forests", "osm_boundaries"} {
		if TableWhitelist[table] {
			t.Fatalf("TableWhitelist[%q] = true, want false", table)
		}
	}
}

func TestTableWhitelistMatchesOSMGrants(t *testing.T) {
	// The import log has a separate grant and is never loaded from staging.
	want := map[string]bool{"osm_import_regions": true}
	for _, table := range osmtables.All() {
		if table.SQLAgent {
			want[table.Name] = true
		}
	}
	got := make(map[string]bool)
	for name, allowed := range TableWhitelist {
		if strings.HasPrefix(name, "osm_") {
			got[name] = allowed
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("OSM whitelist = %v, want granted tables %v", got, want)
	}
}

func TestValidateSQLAllowsReadOnlyRLSTables(t *testing.T) {
	tests := []string{
		"SELECT id FROM activities",
		"SELECT activity_id, start_time FROM activity_laps",
		"SELECT activity_id, metric, source FROM activity_value_decisions",
		"SELECT id, name FROM gear",
		"SELECT id, name FROM tags",
		"SELECT at.activity_id, t.name FROM activity_tags at JOIN tags t ON t.id = at.tag_id",
		"SELECT s.id, s.name FROM segments s",
		"SELECT se.id, s.name FROM segment_efforts se JOIN segments s ON s.id = se.segment_id",
		"SELECT w.id, ws.step_name FROM workouts w JOIN workout_steps ws ON ws.workout_id = w.id",
		"SELECT id, name FROM planned_routes",
		"SELECT id, name FROM automation_rules",
		"SELECT id, name FROM devices",
		"SELECT date FROM health_daily_summary",
		"SELECT id FROM gear_service_events",
		"SELECT id FROM gear_service_intervals",
		"SELECT id FROM activity_climbs",
		"SELECT id FROM activity_weather",
	}
	for _, sql := range tests {
		t.Run(sql, func(t *testing.T) {
			if err := ValidateSQL(sql); err != nil {
				t.Fatalf("ValidateSQL: %v", err)
			}
		})
	}
}

func TestValidateSQLAllowsWhitelistedCTEAndUnion(t *testing.T) {
	sql := `WITH recent AS (SELECT id FROM activities) SELECT id FROM recent UNION SELECT id FROM gear`
	if err := ValidateSQL(sql); err != nil {
		t.Fatalf("ValidateSQL: %v", err)
	}
}

func TestAutofixSQL(t *testing.T) {
	for _, tc := range []struct{ name, sql, want string }{
		{"duration stays", `SELECT duration_s, activity_stops.duration_s AS "duration_s", 'duration_s' FROM activity_stops -- duration_s`, ""},
		{"rounded sum", `SELECT ROUND(SUM(duration_s)/3600.0, 1) FROM activity_stops`, `SELECT ROUND((SUM(duration_s)/3600.0)::numeric, 1) FROM activity_stops`},
		{"nested rounding", `SELECT round(avg(ROUND(x, 2)) + 1, 0) FROM t`, `SELECT round((avg(ROUND((x)::numeric, 2)) + 1)::numeric, 0) FROM t`},
		{"rounding with two commas", `SELECT ROUND(COALESCE(x, 0) * 2, 1)`, `SELECT ROUND((COALESCE(x, 0) * 2)::numeric, 1)`},
		{"rounding around a comment", "SELECT ROUND(x -- , 2)\n, 1)", "SELECT ROUND((x -- , 2)\n)::numeric, 1)"},
		{"already numeric", `SELECT ROUND(x::NUMERIC / 3, 1), ROUND(x), ROUND(x, y), "ROUND"(x, 1)`, ""},
		{"rounding inside a value", `SELECT 'ROUND(x, 1)', "ROUND(x, 1)", $$ROUND(x, 1)$$ /* ROUND(x, 1) */`, ""},
		{"elevation with name", `SELECT ag.elevation AS top, ag.elevation::int FROM activity_geo_tags ag WHERE ag.elevation > 2000`,
			`SELECT COALESCE(ag.ele, ag.ele_m) AS top, COALESCE(ag.ele, ag.ele_m)::int FROM activity_geo_tags ag WHERE COALESCE(ag.ele, ag.ele_m) > 2000`},
		{"elevation keeps its result name", `SELECT DISTINCT ON (agt.name) agt.elevation, agt.name, agt.elevation FROM activities a JOIN activity_geo_tags AS agt ON true ORDER BY agt.name, agt.elevation`,
			`SELECT DISTINCT ON (agt.name) COALESCE(agt.ele, agt.ele_m) AS elevation, agt.name, COALESCE(agt.ele, agt.ele_m) AS elevation FROM activities a JOIN activity_geo_tags AS agt ON true ORDER BY agt.name, COALESCE(agt.ele, agt.ele_m)`},
		{"elevation in subqueries", `SELECT max(x.elevation) FROM (SELECT gt.elevation FROM activity_geo_tags gt) x, (SELECT 1 FROM activity_geo_tags gt) y`,
			`SELECT max(x.elevation) FROM (SELECT COALESCE(gt.ele, gt.ele_m) AS elevation FROM activity_geo_tags gt) x, (SELECT 1 FROM activity_geo_tags gt) y`},
		{"rounded elevation", `SELECT ROUND(ag.elevation, 1) FROM activity_geo_tags ag`, `SELECT ROUND((COALESCE(ag.ele, ag.ele_m))::numeric, 1) FROM activity_geo_tags ag`},
		{"elevation of another table", `SELECT ag.elevation FROM osm_pois ag`, ""},
		{"alias used twice", `SELECT ag.elevation FROM activity_geo_tags ag UNION SELECT ag.elevation FROM osm_pois ag`, ""},
		{"alias of a subquery", `SELECT ag.elevation FROM (SELECT 5 AS elevation FROM activity_geo_tags) ag`, ""},
		{"alias of a named query", `WITH ag AS (SELECT 5 AS elevation) SELECT ag.elevation FROM ag, activity_geo_tags`, ""},
		{"named query hides the table", `WITH activity_geo_tags AS (SELECT 5 AS elevation) SELECT ag.elevation FROM activity_geo_tags ag`, ""},
		{"alias with column names", `SELECT ag.elevation FROM activity_geo_tags ag(a, elevation)`, ""},
		{"alias is also a result name", `SELECT ag.elevation, 1 AS ag FROM activity_geo_tags ag`, ""},
		{"table listed as a value", `SELECT ag.elevation, activity_geo_tags ag FROM activity_geo_tags`, ""},
		{"alias missing", `SELECT ag.elevation FROM activity_geo_tags`, ""},
		{"other names", `SELECT g.elevation, ag."elevation", "ag".elevation, 'ag.elevation', ag.ele, ag.ele_m FROM activity_geo_tags ag, activity_geo_tags g -- ag.elevation`, ""},
		{"unreadable", `SELECT ROUND(x, 1), 'open`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want
			if want == "" {
				want = tc.sql
			}
			got := autofixSQL(tc.sql)
			if got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
			if again := autofixSQL(got); again != got {
				t.Errorf("a second pass changed it to %s", again)
			}
		})
	}
}

// A command word in a title is text. Everything the database could read
// differently, and every other blocked word, stays refused.
func TestValidateSQLCommandWordsInText(t *testing.T) {
	for sql, want := range map[string]error{
		`SELECT title FROM activities WHERE title ILIKE '%copy shop%'`:                  nil,
		`SELECT title FROM activities WHERE title = 'Kay''s copy shop'`:                 nil,
		`SELECT title FROM activities WHERE title IN ('set session', 'set role', 'b')`:  nil,
		`COPY activities TO STDOUT`:                                                     sqlOperation,
		`SELECT copy FROM activities`:                                                   sqlOperation,
		`SELECT 'copy' AS copy FROM activities`:                                         sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'a' SET ROLE none`:                      sqlOperation,
		`SELECT 1 FROM activities WHERE title = E'copy shop'`:                           sqlOperation,
		`SELECT 1 FROM activities WHERE title = U&'copy shop'`:                          sqlOperation,
		`SELECT 1 FROM activities WHERE title = $$copy shop$$`:                          sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'copy \ shop'`:                          sqlOperation,
		"SELECT 1 FROM activities WHERE title = 'a'\n'copy shop'":                       sqlOperation,
		`SELECT 1 FROM activities WHERE title IN (E'a', 'copy shop')`:                   sqlOperation,
		`SELECT 1 FROM activities WHERE title IN ('copy shop', $$a$$)`:                  sqlOperation,
		`SELECT 1 FROM activities WHERE title IN ('a\b', 'copy shop')`:                  sqlOperation,
		`SELECT "copy shop" FROM activities`:                                            sqlOperation,
		`SELECT 1 FROM activities /* copy */`:                                           sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'copy`:                                  sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'pg_sleep'`:                             sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'current_user'`:                         sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'user_id = 1'`:                          sqlOperation,
		`SELECT 1 FROM activities WHERE title = 'pg_catalog'`:                           sqlCatalog,
		`SELECT 1 FROM users WHERE username = 'copy shop'`:                              sqlSource,
		`SELECT 1 FROM activities WHERE title = 'copy shop'; SELECT 2`:                  sqlStatement,
		`SELECT 1 FROM activities a JOIN gear g ON g.user_id = a.user_id`:               sqlOperation,
		`SELECT 1 FROM activities a JOIN gear g ON g.user_id IS NOT DISTINCT FROM a.id`: sqlSource,
	} {
		if err := ValidateSQL(sql); err != want {
			t.Errorf("%s: %v, want %v", sql, err, want)
		}
	}
}

var everyArea = NewAccessRights(DefaultAccessSettings()).ReadableAreas()

func TestSQLAgentExecuteUsesReadonlyPoolAndSlicesRows(t *testing.T) {
	ctx := context.Background()
	db := openSQLAgentTestDB(t)
	agent := NewSQLAgent(db)

	rows, more, err := agent.ExecuteSQL(ctx, `SELECT generate_series(1, 200) AS n`, "00000000-0000-0000-0000-000000000123", everyArea, 100)
	if err != nil {
		t.Fatalf("ExecuteSQL: %v", err)
	}
	if len(rows) != 100 || !more {
		t.Fatalf("row count = %d, more = %v, want 100 with overflow", len(rows), more)
	}
	if rows[0]["n"] == nil {
		t.Fatalf("first row missing n: %#v", rows[0])
	}
}

func TestSQLAgentValueDecisionsAreScopedToUser(t *testing.T) {
	ctx := context.Background()
	db := openSQLAgentTestDB(t)
	agent := NewSQLAgent(db)

	var userIDs, activityIDs [2]string
	for i := range 2 {
		name := "sqlagent-vd-" + uuid.NewString()
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO users (username, email, registration_source)
			VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&userIDs[i]); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		userID := userIDs[i]
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
		})
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, title, started_at)
			VALUES ($1, 'hiking', 'Synthetic', now()) RETURNING id`, userIDs[i]).Scan(&activityIDs[i]); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin)
			VALUES ($1, $2, 'distance', 'file', 'auto')`, activityIDs[i], userIDs[i]); err != nil {
			t.Fatalf("insert value decision: %v", err)
		}
	}

	rows, _, err := agent.ExecuteSQL(ctx, `SELECT activity_id::text AS activity_id FROM activity_value_decisions`, userIDs[0], everyArea, 100)
	if err != nil {
		t.Fatalf("ExecuteSQL: %v", err)
	}
	if len(rows) != 1 || rows[0]["activity_id"] != activityIDs[0] {
		t.Fatalf("rows = %#v, want only activity %s", rows, activityIDs[0])
	}
}

// Zone confirmations are visible to the API only.
func TestSQLAgentSegmentsDoNotShowZoneConfirmations(t *testing.T) {
	ctx := context.Background()
	db := openSQLAgentTestDB(t)
	agent := NewSQLAgent(db)

	var ownerID, viewerID string
	for _, target := range []*string{&ownerID, &viewerID} {
		name := "sqlagent-seg-" + uuid.NewString()
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO users (username, email, registration_source)
			VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(target); err != nil {
			t.Fatalf("insert user: %v", err)
		}
	}
	var activityID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, title, started_at)
		VALUES ($1, 'cycling', 'Synthetic', now()) RETURNING id`, ownerID).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1::uuid[])`, []string{ownerID, viewerID})
	})

	suffix := uuid.NewString()
	for _, confirmed := range []bool{false, true} {
		if confirmed {
			if _, err := db.Pool.Exec(ctx, `
				INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
				VALUES ($1, 'Synthetic', 'circle', ST_SetSRID(ST_MakePoint(8, 49), 4326), 50, true)`, ownerID); err != nil {
				t.Fatalf("insert privacy zone: %v", err)
			}
		}
		segment, err := db.CreateSegment(ctx, ownerID, &model.SegmentCreate{
			Name:                 fmt.Sprintf("zone-%t-%s", confirmed, suffix),
			SportGroup:           "bike",
			SegmentType:          "standard",
			Visibility:           "public",
			GeoJSONTrack:         `{"type":"LineString","coordinates":[[8,49],[8.001,49.001]]}`,
			SourceActivityID:     &activityID,
			PrivacyZoneConfirmed: confirmed,
		})
		if err != nil {
			t.Fatalf("create segment: %v", err)
		}
		var stored bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM segment_zone_confirmations WHERE segment_id = $1)`, segment.ID).Scan(&stored); err != nil {
			t.Fatalf("load confirmation: %v", err)
		}
		if stored != confirmed {
			t.Fatalf("confirmation stored = %t, want %t", stored, confirmed)
		}
	}

	rows, _, err := agent.ExecuteSQL(ctx, `SELECT * FROM segments WHERE name LIKE '%`+suffix+`' ORDER BY name`, viewerID, everyArea, 10)
	if err != nil {
		t.Fatalf("ExecuteSQL: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("visible segments = %d, want 2", len(rows))
	}
	for column, value := range rows[0] {
		switch column {
		case "id", "name", "created_at":
			continue
		}
		if !reflect.DeepEqual(value, rows[1][column]) {
			t.Errorf("column %s tells the segments apart: %v and %v", column, value, rows[1][column])
		}
	}
	if _, _, err := agent.ExecuteSQL(ctx, `SELECT * FROM segment_zone_confirmations`, viewerID, everyArea, 10); err == nil {
		t.Error("segment_zone_confirmations is readable")
	}
}

func TestCollectRowsStopsAtRequestedLimit(t *testing.T) {
	rows := &countingRows{total: 1000}

	got, err := collectRows(rows, 101)
	if err != nil {
		t.Fatalf("collectRows: %v", err)
	}
	if len(got) != 101 {
		t.Fatalf("row count = %d, want 101", len(got))
	}
	if rows.valuesCalls != 101 {
		t.Fatalf("materialized rows = %d, want 101", rows.valuesCalls)
	}
	if rows.nextCalls != 101 {
		t.Fatalf("Next calls = %d, want 101", rows.nextCalls)
	}
	if !rows.closed {
		t.Fatal("rows were not closed after reaching the collection limit")
	}
}

// The driver delivers ids as 16 bytes. Reading them as text or binary must
// give the same rows, and only typed ids may change.
func TestCollectRowsShowsIDsAsText(t *testing.T) {
	const id = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	pool := testdb.Open(t)
	for _, tc := range []struct{ name, columns, want string }{
		{"id", `'` + strings.ToUpper(id) + `'::uuid AS id`, `{"id":"` + id + `"}`},
		{"other name", `'` + id + `'::uuid AS "Tour"`, `{"Tour":"` + id + `"}`},
		{"no id", `NULL::uuid AS id, NULL::uuid[] AS ids`, `{"id":null,"ids":null}`},
		{"list", `ARRAY['` + id + `', NULL]::uuid[] AS ids, ARRAY[]::uuid[] AS none`, `{"ids":["` + id + `",null],"none":[]}`},
		{"nested list", `ARRAY[['` + id + `'], [NULL]]::uuid[] AS ids`, `{"ids":["` + id + `",null]}`},
		{"text and JSON", `upper('` + id + `') AS id, jsonb_build_object('id', '` + strings.ToUpper(id) + `'::text) AS doc`, `{"doc":{"id":"` + strings.ToUpper(id) + `"},"id":"` + strings.ToUpper(id) + `"}`},
		{"other bytes and numbers", `decode('000102030405060708090a0b0c0d0e0f', 'hex') AS id, ARRAY[1, 2] AS ids`, `{"id":"AAECAwQFBgcICQoLDA0ODw==","ids":[1,2]}`},
	} {
		for name, mode := range map[string]pgx.QueryExecMode{"binary": pgx.QueryExecModeCacheStatement, "text": pgx.QueryExecModeSimpleProtocol} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				rows, err := pool.Query(t.Context(), "SELECT "+tc.columns, mode)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				got, err := collectRows(rows, 10)
				if err != nil || len(got) != 1 {
					t.Fatalf("rows = %v, %v", got, err)
				}
				if raw, err := json.Marshal(got[0]); err != nil || string(raw) != tc.want {
					t.Errorf("row = %s, %v; want %s", raw, err, tc.want)
				}
			})
		}
	}
	for typeOID, value := range map[uint32]any{pgtype.UUIDOID: "text", pgtype.UUIDArrayOID: []any{int64(1)}} {
		if got, err := readableID(typeOID, value); err == nil {
			t.Errorf("unexpected driver value became %v", got)
		}
	}
}

// The driver splits a record into its fields only in the binary format. As text,
// like the row of a stored table, it is one string that shows ids already.
func TestCollectRowsShowsIDsInRecordsAsText(t *testing.T) {
	const id = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	pool := testdb.Open(t)
	for _, tc := range []struct{ name, query, want string }{
		{"record", `SELECT ROW('` + id + `'::uuid, 1, NULL::uuid) AS r`, `["` + id + `",1,null]`},
		{"row of a query", `SELECT x AS r FROM (SELECT '` + id + `'::uuid AS id, 'Loop' AS name) x`, `["` + id + `","Loop"]`},
		{"list of rows", `SELECT array_agg(x) AS r FROM (SELECT '` + id + `'::uuid AS id, 'Loop' AS name) x`, `[["` + id + `","Loop"]]`},
		{"nested", `SELECT ROW(ROW('` + id + `'::uuid), ARRAY['` + id + `', NULL]::uuid[]) AS r`, `[["` + id + `"],["` + id + `",null]]`},
		{"no id", `SELECT ROW(decode('000102030405060708090a0b0c0d0e0f', 'hex'), ARRAY[1, 2], '` + strings.ToUpper(id) + `'::text) AS r`, `["AAECAwQFBgcICQoLDA0ODw==",[1,2],"` + strings.ToUpper(id) + `"]`},
		{"missing", `SELECT NULL::record AS r`, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := pool.Query(t.Context(), tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			got, err := collectRows(rows, 10)
			if err != nil || len(got) != 1 {
				t.Fatalf("rows = %v, %v", got, err)
			}
			if raw, err := json.Marshal(got[0]["r"]); err != nil || string(raw) != tc.want {
				t.Errorf("record = %s, %v; want %s", raw, err, tc.want)
			}
		})
	}
}

func TestCollectRowsRequiresUniqueNames(t *testing.T) {
	pool := testdb.Open(t)
	for columns, unique := range map[string]bool{
		`1 AS id, 2 AS id`:     false,
		`1 AS id, 2 AS ID`:     false,
		`1, 2`:                 false,
		`1 AS id, 2 AS "ID"`:   true,
		`1 AS id, 2 AS id_two`: true,
	} {
		for _, where := range []string{"", " WHERE false"} {
			for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeCacheStatement, pgx.QueryExecModeSimpleProtocol} {
				rows, err := pool.Query(t.Context(), "SELECT "+columns+where, mode)
				if err != nil {
					t.Fatal(err)
				}
				_, err = collectRows(rows, 10)
				rows.Close()
				code, hint, counts := SQLDiagnostic(err)
				if unique && err != nil || !unique && (code != "sql_field" || !counts || hint != "Choose a unique name for every result column.") {
					t.Errorf("%s%s: %v (%s, %t)", columns, where, err, code, counts)
				}
			}
		}
	}
}

func TestSQLAgentExecuteRejectsValidatorFailures(t *testing.T) {
	ctx := context.Background()
	db := openSQLAgentTestDB(t)
	agent := NewSQLAgent(db)

	if _, _, err := agent.ExecuteSQL(ctx, `SELECT * FROM users`, "00000000-0000-0000-0000-000000000123", everyArea, 100); err == nil {
		t.Fatal("ExecuteSQL returned nil error, want validator error")
	}
}

func TestSQLAgentCorrectsInvalidMaintenanceQuery(t *testing.T) {
	sqlAgent := NewSQLAgent(openSQLAgentTestDB(t))
	userID := uuid.NewString()
	for _, tc := range []struct{ query, reason string }{
		{"SELECT * FROM missing_table", "sql_source"},
		{"SELECT * FROM information_schema.columns", "sql_catalog"},
		{"SELECT threshold_value FROM gear_service_intervals", "sql_field"},
		{"SELECT interval_value FROM gear_service_intervals WHERE", "sql_statement"},
	} {
		_, _, err := sqlAgent.ExecuteSQL(t.Context(), tc.query, userID, everyArea, 100)
		if code, _, counts := SQLDiagnostic(err); code != tc.reason || !counts {
			t.Errorf("%s: got %q (%v), want %q", tc.query, code, err, tc.reason)
		}
	}
	// Execute the documented columns through the same restricted role as the tool.
	rows, more, err := sqlAgent.ExecuteSQL(t.Context(), `
		SELECT i.id, i.component_id, i.name, i.interval_type, i.interval_value,
		       i.is_recurring, i.last_service_at, i.last_service_distance_m,
		       i.next_due_at, i.metric_key, i.last_service_metric_value
		FROM gear_service_intervals i JOIN gear_components c ON c.id = i.component_id`, userID, everyArea, 100)
	if err != nil || rows == nil || len(rows) != 0 || more {
		t.Fatalf("corrected query returned rows=%v more=%v err=%v", rows, more, err)
	}
}

// The tables end where the workshop journal of an account begins.
func TestSQLAgentRefusesSourcesTheJournalKeeps(t *testing.T) {
	db := openSQLAgentTestDB(t)
	owner := uuid.NewString()
	for _, sql := range []string{
		`INSERT INTO users(id,username,email) VALUES($1::uuid,'sql-'||$1::uuid,$1::uuid||'@example.test')`,
		`INSERT INTO workshop_accounts(user_id,taken_over_at) VALUES($1,now()) ON CONFLICT(user_id) DO UPDATE SET taken_over_at=now()`,
	} {
		if _, err := db.Pool.Exec(t.Context(), sql, owner); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })
	for query, want := range map[string]string{
		"SELECT count(*) FROM gear_components":                                                     "",
		"SELECT count(*) FROM gear_components c JOIN gear_service_events e ON e.component_id=c.id": "sql_source",
		"SELECT count(*) FROM gear_service_intervals":                                              "sql_source",
	} {
		_, _, err := NewSQLAgent(db).ExecuteSQL(t.Context(), query, owner, everyArea, 10)
		if code, _, _ := SQLDiagnostic(err); code != want || want == "" && err != nil {
			t.Errorf("%s: %q %v, want %q", query, code, err, want)
		}
	}
}

func TestSQLAgentRolePrivilegesMatchWhitelistAndRLS(t *testing.T) {
	ctx := context.Background()
	db := openSQLAgentTestDB(t)

	// 1. Verify skadia_sql_agent SELECT privileges across all non-extension
	// tables in public match TableWhitelist 1:1 (0 extra, 0 missing).
	grantedTables, rlsEnabled := testdb.ReaderGrants(t, db.Pool, "skadia_sql_agent")

	var extra, missing []string
	for tbl := range grantedTables {
		if !TableWhitelist[tbl] {
			extra = append(extra, tbl)
		}
	}
	for tbl := range TableWhitelist {
		if !grantedTables[tbl] {
			missing = append(missing, tbl)
		}
	}
	sort.Strings(extra)
	sort.Strings(missing)
	if len(extra) > 0 {
		t.Fatalf("skadia_sql_agent has SELECT on tables outside TableWhitelist: %v", extra)
	}
	if len(missing) > 0 {
		t.Fatalf("skadia_sql_agent lacks SELECT on TableWhitelist tables: %v", missing)
	}
	if len(TableWhitelist) != 41 {
		t.Fatalf("len(TableWhitelist) = %d, want 41", len(TableWhitelist))
	}

	// 2. Every non-OSM table in TableWhitelist must have RLS enabled AND an
	// active SELECT policy for skadia_sql_agent referencing app.current_user_id.
	for tbl := range TableWhitelist {
		if strings.HasPrefix(tbl, "osm_") {
			continue
		}
		if !rlsEnabled[tbl] {
			t.Errorf("TableWhitelist table %s does not have RLS enabled", tbl)
		}
		var policyCount int
		if err := db.Pool.QueryRow(ctx, `
			SELECT COUNT(*)
			FROM pg_policies
			WHERE schemaname = 'public'
			  AND tablename = $1
			  AND cmd = 'SELECT'
			  AND public.skadia_db_role('skadia_sql_agent') = ANY(roles)
			  AND qual LIKE '%app.current_user_id%'
		`, tbl).Scan(&policyCount); err != nil {
			t.Fatalf("query pg_policies for %s: %v", tbl, err)
		}
		if policyCount == 0 {
			t.Errorf("TableWhitelist table %s lacks a SELECT RLS policy for skadia_sql_agent using app.current_user_id", tbl)
		}
	}

	agentRole := dbrole.ForDatabase(dbrole.SQLAgent, db.Pool.Config().ConnConfig.Database)
	// 3. Verify defense-in-depth at the DB layer: even bypassing ValidateSQL,
	// skadia_sql_agent cannot query unscoped tables OR call set_config/dynamic SQL.
	for _, forbidden := range []string{"activity_streams", "gear_documents", "users", "analytics_cache"} {
		tx, err := db.ReadonlyPool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin readonly tx: %v", err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{agentRole}.Sanitize()); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("SET LOCAL ROLE skadia_sql_agent: %v", err)
		}
		var cnt int
		err = tx.QueryRow(ctx, "SELECT COUNT(*) FROM "+forbidden).Scan(&cnt)
		_ = tx.Rollback(ctx)
		if err == nil {
			t.Fatalf("skadia_sql_agent unexpectedly succeeded reading %s", forbidden)
		}
	}
	for _, forbiddenFn := range []string{
		`SELECT set_config('role', 'none', true)`,
		`SELECT set_config('app.current_user_id', '00000000-0000-0000-0000-000000000000', true)`,
		`SELECT count(*) FROM ts_stat('SELECT to_tsvector(''a'')')`,
		`SELECT query_to_xml('SELECT 1', true, true, '')`,
	} {
		tx, err := db.ReadonlyPool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin readonly tx: %v", err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{agentRole}.Sanitize()); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("SET LOCAL ROLE skadia_sql_agent: %v", err)
		}
		var dummy any
		err = tx.QueryRow(ctx, forbiddenFn).Scan(&dummy)
		_ = tx.Rollback(ctx)
		if err == nil {
			t.Fatalf("skadia_sql_agent unexpectedly succeeded calling %s", forbiddenFn)
		}
	}

	// 4. End-to-end ExecuteSQL cross-tenant isolation on segments (public/private/shared),
	// workouts, and workout_steps.
	userA := uuid.NewString()
	userB := uuid.NewString()
	userC := uuid.NewString()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM health_sleep WHERE user_id = $1`, userA)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by IN ($1, $2, $3)`, userA, userB, userC)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE owner_user_id IN ($1, $2, $3)`, userA, userB, userC)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id IN ($1, $2, $3)`, userA, userB, userC)
	})
	for i, uid := range []string{userA, userB, userC} {
		if _, err := db.Pool.Exec(ctx,
			`INSERT INTO users (id, username, email, password_hash) VALUES ($1, $2, $3, 'hash')`,
			uid, "sql_iso_"+uid[:8], "sql_iso_"+uid[:8]+"@example.test",
		); err != nil {
			t.Fatalf("insert user %d: %v", i, err)
		}
	}

	scopeID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO object_access_scopes (id, owner_kind, owner_user_id, scope_kind, created_by)
		VALUES ($1, 'user', $2, 'manual', $2)
	`, scopeID, userA); err != nil {
		t.Fatalf("insert scope: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO object_access_grants (id, access_scope_id, principal_kind, principal_user_id, permission)
		VALUES ($1, $2, 'user', $3, 'view')
	`, uuid.NewString(), scopeID, userB); err != nil {
		t.Fatalf("insert grant: %v", err)
	}

	segPub := uuid.NewString()
	segPriv := uuid.NewString()
	segShared := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, visibility, access_scope_id) VALUES
		($1, $4, 'SQLAgent Public', 'public', NULL),
		($2, $4, 'SQLAgent Private', 'private', NULL),
		($3, $4, 'SQLAgent Shared', 'shared', $5)
	`, segPub, segPriv, segShared, userA, scopeID); err != nil {
		t.Fatalf("insert segments: %v", err)
	}

	workoutID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO workouts (id, user_id, name, source_hash)
		VALUES ($1, $2, 'SQLAgent Workout', 'sql-iso-hash')
	`, workoutID, userA); err != nil {
		t.Fatalf("insert workout: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO workout_steps (id, workout_id, message_index, step_name)
		VALUES ($1, $2, 0, 'Main Set')
	`, uuid.NewString(), workoutID); err != nil {
		t.Fatalf("insert workout_step: %v", err)
	}

	agent := NewSQLAgent(db)
	segQuery := "SELECT id FROM segments WHERE id IN ('" + segPub + "', '" + segPriv + "', '" + segShared + "')"
	for _, tc := range []struct {
		name string
		uid  string
		want int
	}{
		{name: "owner", uid: userA, want: 3},
		{name: "grantee", uid: userB, want: 2},
		{name: "unrelated", uid: userC, want: 1},
	} {
		got, _, err := agent.ExecuteSQL(ctx, segQuery, tc.uid, everyArea, 10)
		if err != nil {
			t.Fatalf("ExecuteSQL segments (%s): %v", tc.name, err)
		}
		if len(got) != tc.want {
			t.Fatalf("ExecuteSQL segments (%s): got %d rows, want %d", tc.name, len(got), tc.want)
		}
	}

	wQuery := "SELECT w.id, ws.step_name FROM workouts w JOIN workout_steps ws ON ws.workout_id = w.id WHERE w.id = '" + workoutID + "'"
	if got, _, err := agent.ExecuteSQL(ctx, wQuery, userA, everyArea, 10); err != nil || len(got) != 1 {
		t.Fatalf("ExecuteSQL workouts (owner): got %d, err=%v, want 1", len(got), err)
	}
	if got, _, err := agent.ExecuteSQL(ctx, wQuery, userB, everyArea, 10); err != nil || len(got) != 0 {
		t.Fatalf("ExecuteSQL workouts (other): got %d, err=%v, want 0", len(got), err)
	}

	// The model may use the rule for the time asleep.
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_sleep (user_id, calendar_date, sleep_start_utc, sleep_end_utc)
		VALUES ($1, '2026-06-15', '2026-06-14T22:00:00Z', '2026-06-15T05:00:00Z')`, userA); err != nil {
		t.Fatalf("insert sleep: %v", err)
	}
	got, _, err := agent.ExecuteSQL(ctx, `SELECT health_sleep_seconds(deep_seconds, light_seconds, rem_seconds, sleep_start_utc, sleep_end_utc) / 3600 AS hours FROM health_sleep`, userA, everyArea, 10)
	if err != nil || len(got) != 1 || fmt.Sprint(got[0]["hours"]) != "7" {
		t.Fatalf("ExecuteSQL sleep = %v, %v, want 7 hours", got, err)
	}
}

type countingRows struct {
	total       int
	nextCalls   int
	valuesCalls int
	closed      bool
}

func (r *countingRows) Close() {
	r.closed = true
}

func (r *countingRows) Err() error {
	return nil
}

func (r *countingRows) CommandTag() pgconn.CommandTag {
	return pgconn.CommandTag{}
}

func (r *countingRows) FieldDescriptions() []pgconn.FieldDescription {
	return []pgconn.FieldDescription{{Name: "n"}}
}

func (r *countingRows) Next() bool {
	if r.closed || r.nextCalls >= r.total {
		r.closed = true
		return false
	}
	r.nextCalls++
	return true
}

func (r *countingRows) Scan(dest ...any) error {
	return nil
}

func (r *countingRows) Values() ([]any, error) {
	r.valuesCalls++
	return []any{r.valuesCalls}, nil
}

func (r *countingRows) RawValues() [][]byte {
	return nil
}

func (r *countingRows) Conn() *pgx.Conn {
	return nil
}

func (r *countingRows) TypeMap() *pgtype.Map {
	return nil
}

func openSQLAgentTestDB(t *testing.T) *database.DB {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.RequireSafeDSN(t)
	roDSN := testdb.ReadonlyDSN(t)
	db, err := database.New(ctx, dsn)
	if err != nil {
		t.Fatalf("database.New: %v", err)
	}
	t.Cleanup(db.Close)
	if err := db.OpenReadonly(ctx, roDSN); err != nil {
		t.Fatalf("OpenReadonly: %v", err)
	}
	return db
}
