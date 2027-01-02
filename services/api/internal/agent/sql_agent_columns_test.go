package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestLimitSQLColumnsCoversNamedTables(t *testing.T) {
	for _, sql := range []string{
		"SELECT id FROM activities",
		"SELECT 'segment_efforts' AS name FROM activities",
		"SELECT id FROM activities -- not segment_efforts",
		"SELECT id FROM activities /* segment_efforts */",
	} {
		if got, err := limitSQLColumns(sql); err != nil || got != sql {
			t.Errorf("%s became %q, %v", sql, got, err)
		}
	}
	for _, sql := range []string{
		"SELECT id FROM segment_efforts",
		`SELECT id FROM "segment_efforts"`,
		"SELECT id FROM SEGMENT_EFFORTS -- last line",
		"SELECT id FROM activities a JOIN segment_efforts se ON se.activity_id = a.id",
		"WITH segment_efforts AS (SELECT 1 AS id) SELECT id FROM segment_efforts",
	} {
		got, err := limitSQLColumns(sql)
		if err != nil || !strings.HasPrefix(got, "WITH segment_efforts AS NOT MATERIALIZED (SELECT id, ") ||
			!strings.HasSuffix(got, " FROM public.segment_efforts) SELECT * FROM ("+sql+"\n) query") {
			t.Errorf("%s became %q, %v", sql, got, err)
		}
		for _, column := range sqlLimitedTables["segment_efforts"].hidden {
			if strings.Contains(strings.TrimSuffix(got, sql+"\n) query"), column) {
				t.Errorf("%s reads %s", sql, column)
			}
		}
	}
	if _, err := limitSQLColumns("SELECT 'open FROM segment_efforts"); !errors.Is(err, sqlStatement) {
		t.Errorf("unreadable query: %v", err)
	}
}

// sqlReviewedColumns are the columns that sqlNeedsReview finds in the other
// tables of free queries. Each one was looked at: it holds map data, or values
// of the account that belong to the data area of its table.
var sqlReviewedColumns = []string{
	"activities.data_visibility",
	"activity_enrichments.ranges",
	"activity_gear_assignments.attributes",
	"activity_geo_tags.meta",
	"activity_value_decisions.reason_params",
	"gear.applicable_sport_predicates", "gear.attributes", "gear.modifiers",
	"gear_components.attributes",
	"gear_service_events.metric_snapshot",
	"health_daily_summary.extra_data", "health_daily_summary.metric_meta",
	"health_sleep.extra_data", "health_sleep.metric_meta",
	"health_snapshots.extra_data", "health_snapshots.metric_meta",
	"health_weight_entries.extra_data", "health_weight_entries.metric_meta",
	"osm_pistes.tags", "osm_pois.tags", "osm_routes.tags", "osm_ways.tags",
	"planned_routes.elevation_profile", "planned_routes.enrichment", "planned_routes.segments",
	"planned_routes.source_url", "planned_routes.waypoints",
	"segments.allowed_predicates", "segments.segment_type_meta",
	"user_daily_features.value_json",
}

// sqlNeedsReview picks the columns whose type does not say what they hold:
// structured and binary values, and those named like an address, a path or a
// credential. It does not judge other text columns and lists.
const sqlNeedsReview = `data_type IN ('json', 'jsonb', 'xml', 'bytea')
	OR column_name ~ '(^|_)(url|uri|path|host|token|secret|password|credentials?|enc)(_|$)'`

// A column added to a table of sqlLimitedTables has to be put into one of its
// lists: shown to free queries or not. In the other tables a column that
// sqlNeedsReview finds needs a decision: put its table into sqlLimitedTables,
// or the column into sqlReviewedColumns.
func TestSQLAgentColumnsAreClassified(t *testing.T) {
	db := openSQLAgentTestDB(t)
	for table := range sqlLimitedTables {
		if !TableWhitelist[table] {
			t.Errorf("%s is no table of free queries", table)
		}
	}
	rows, err := db.Pool.Query(t.Context(), `
		SELECT table_name::text, column_name::text, `+sqlNeedsReview+` FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = ANY($1::text[])`, slices.Collect(maps.Keys(TableWhitelist)))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	stored := map[string][]string{}
	var review []string
	for rows.Next() {
		var table, column string
		var needsReview bool
		if err := rows.Scan(&table, &column, &needsReview); err != nil {
			t.Fatal(err)
		}
		if _, limited := sqlLimitedTables[table]; limited {
			stored[table] = append(stored[table], column)
		} else if needsReview {
			review = append(review, table+"."+column)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for table, columns := range sqlLimitedTables {
		listed := slices.Sorted(slices.Values(slices.Concat(columns.shown, columns.hidden)))
		if slices.Sort(stored[table]); !slices.Equal(listed, stored[table]) {
			t.Errorf("%s: sqlLimitedTables names %v, the table has %v", table, listed, stored[table])
		}
	}
	slices.Sort(review)
	if reviewed := slices.Sorted(slices.Values(sqlReviewedColumns)); !slices.Equal(review, reviewed) {
		t.Errorf("columns that need a decision: %v, reviewed: %v", review, reviewed)
	}
}

// wholeRowQueries read rows of a table without naming a column.
func wholeRowQueries(table string) []string {
	queries := []string{
		"SELECT * FROM %[1]s",
		"SELECT r.* FROM %[1]s r",
		"SELECT r AS whole FROM %[1]s r",
		"SELECT r::text AS whole FROM %[1]s r",
		"SELECT to_jsonb(r) AS whole FROM %[1]s r",
		"SELECT SUBSTRING(r::text FROM 1) AS whole FROM %[1]s r",
		"SELECT row_to_json(r) AS whole FROM %[1]s AS r",
		"SELECT to_jsonb(%[1]s) AS whole FROM %[1]s",
		"SELECT jsonb_agg(q) AS whole FROM (SELECT * FROM %[1]s) q",
		"SELECT * FROM (TABLE %[1]s) q",
		"SELECT * FROM ONLY %[1]s",
		`SELECT * FROM "%[1]s"`,
		"WITH %[1]s AS (SELECT * FROM %[1]s) SELECT * FROM %[1]s",
		"WITH mine AS MATERIALIZED (SELECT * FROM %[1]s) SELECT to_json(mine) AS whole FROM mine",
		"SELECT (SELECT jsonb_agg(r) FROM %[1]s r) AS whole",
		"SELECT q.whole FROM (SELECT 1 AS n) one CROSS JOIN LATERAL (SELECT to_jsonb(r) AS whole FROM %[1]s r) q",
		"SELECT * FROM %[1]s UNION ALL SELECT * FROM %[1]s",
	}
	for i := range queries {
		queries[i] = fmt.Sprintf(queries[i], table)
	}
	return queries
}

// columnQueries name one column of a table in different places.
func columnQueries(table, column string) []string {
	queries := []string{
		"SELECT %[2]s FROM %[1]s",
		"SELECT r.%[2]s FROM %[1]s r",
		"SELECT (r).%[2]s AS v FROM %[1]s r",
		`SELECT "%[2]s" FROM "%[1]s"`,
		"SELECT count(*) AS n FROM %[1]s WHERE %[2]s IS NOT NULL",
		"SELECT 1 AS n FROM %[1]s ORDER BY %[2]s",
		"SELECT max(v) AS v FROM (SELECT %[2]s::text AS v FROM %[1]s) q",
		"SELECT (SELECT max(%[2]s::text) FROM %[1]s) AS v",
		"SELECT TRIM('x' FROM %[2]s::text) AS v FROM %[1]s",
		"WITH mine AS (SELECT * FROM %[1]s) SELECT %[2]s FROM mine",
		"SELECT %[2]s FROM ONLY %[1]s",
		"SELECT 1 / 0 AS n FROM %[1]s WHERE %[2]s::text::int = 1",
		"SELECT count(*) AS n FROM %[1]s -- columns\nWHERE %[2]s IS NOT NULL -- end",
	}
	for i := range queries {
		queries[i] = fmt.Sprintf(queries[i], table, column)
	}
	return queries
}

// Free queries leave out what dedicated tools or the administration show.
func TestSQLAgentReadsShownColumnsOnly(t *testing.T) {
	db := openSQLAgentTestDB(t)
	program := &database.DB{}
	program.Pool, program.Accounts = strict.Open(t)
	if err := program.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.ReadonlyPool.Close)
	sqlAgent := NewSQLAgent(program)

	const marker = "synthetic-marker"
	userID, name := uuid.NewString(), "sqlagent-columns-"+uuid.NewString()
	t.Cleanup(func() {
		for sql, arg := range map[string]string{
			`DELETE FROM osm_import_regions WHERE region_id = $1`: name,
			`DELETE FROM users WHERE id = $1`:                     userID,
		} {
			if _, err := db.Pool.Exec(context.Background(), sql, arg); err != nil {
				t.Error(err)
			}
		}
	})
	value := `[{"value":"` + marker + `"}]`
	for _, insert := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $3, 'test')`, []any{userID, name, name + "@example.test"}},
		{`INSERT INTO automation_rules (user_id, name, conditions, condition_groups, actions, branches, last_warning_message, gear_delivery_digest)
			VALUES ($1, 'Synthetic rule', $2, $2, $2, $2, $3, $4)`, []any{userID, value, marker, bytes.Repeat([]byte{7}, 32)}},
		{`INSERT INTO tags (user_id, name, conditions, condition_groups) VALUES ($1, 'Synthetic tag', $2, $2)`, []any{userID, value}},
		{`INSERT INTO osm_import_regions (region_id, label, continent, pbf_path, replication_url)
			VALUES ($1, 'Synthetic region', 'europe', $2, $2)`, []any{name, marker}},
	} {
		if _, err := db.Pool.Exec(t.Context(), insert.sql, insert.args...); err != nil {
			t.Fatalf("%s: %v", insert.sql, err)
		}
	}

	assistant := dbaccount.As(t.Context(), userID)
	external := WithAccess(assistant, ExternalAccess(uuid.NewString()))
	for _, table := range []struct {
		name          string
		shown, hidden []string
	}{
		{"automation_rules", []string{"id", "name", "is_active", "priority", "trigger_event", "last_warning_code"},
			[]string{"conditions", "condition_groups", "actions", "branches", "last_warning_message", "gear_delivery_digest"}},
		{"tags", []string{"id", "name", "category", "is_system", "description"}, []string{"conditions", "condition_groups"}},
		{"osm_import_regions", []string{"region_id", "label", "status", "data_date"}, []string{"pbf_path", "replication_url"}},
	} {
		for entry, ctx := range map[string]context.Context{"assistant": assistant, "external": external} {
			for _, query := range wholeRowQueries(table.name) {
				rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100)
				if err != nil || len(rows) == 0 {
					t.Errorf("%s, %s: %d rows, %v", entry, query, len(rows), err)
					continue
				}
				encoded, err := json.Marshal(rows)
				if err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				if strings.Contains(string(encoded), marker) {
					t.Errorf("%s, %s returns a value of a hidden column", entry, query)
				}
				for _, column := range table.hidden {
					if strings.Contains(string(encoded), `"`+column+`"`) {
						t.Errorf("%s, %s returns %s", entry, query, column)
					}
				}
			}
			for _, column := range table.hidden {
				for _, query := range columnQueries(table.name, column) {
					if rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100); !errors.Is(err, sqlField) {
						t.Errorf("%s, %s: %v, %v; want an invalid column", entry, query, rows, err)
					}
				}
			}
			for _, query := range []string{
				"SELECT " + table.hidden[0] + " FROM public." + table.name,
				"SELECT query_to_xml('TABLE " + table.name + "', true, true, '') AS whole",
				"WITH gone AS (DELETE FROM " + table.name + " RETURNING *) SELECT * FROM gone",
				"WITH changed AS (UPDATE " + table.name + " SET " + table.hidden[0] + " = NULL RETURNING *) SELECT * FROM changed",
			} {
				if rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100); err == nil {
					t.Errorf("%s, %s was accepted: %v", entry, query, rows)
				}
			}
			query := "SELECT " + strings.Join(table.shown, ", ") + " FROM " + table.name + " LIMIT 1"
			if rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100); err != nil || len(rows) != 1 || len(rows[0]) != len(table.shown) {
				t.Errorf("%s, %s: %v, %v", entry, query, rows, err)
			}
		}
	}
}

func TestSQLAgentDoesNotReadStoredRanks(t *testing.T) {
	ctx := context.Background()
	db := openSQLAgentTestDB(t)
	program := &database.DB{}
	program.Pool, program.Accounts = strict.Open(t)
	if err := program.OpenReadonly(ctx, testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.ReadonlyPool.Close)
	sqlAgent := NewSQLAgent(program)

	var userID, segmentID, versionID, activityID, gearID string
	t.Cleanup(func() {
		if userID == "" {
			return
		}
		for _, sql := range []string{`DELETE FROM segment_efforts WHERE user_id = $1`, `DELETE FROM segments WHERE created_by = $1`, `DELETE FROM users WHERE id = $1`} {
			if _, err := db.Pool.Exec(context.Background(), sql, userID); err != nil {
				t.Error(err)
			}
		}
	})
	name := "sqlagent-ranks-" + uuid.NewString()
	for _, insert := range []struct {
		into *string
		sql  string
		args func() []any
	}{
		{&userID, `INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id`,
			func() []any { return []any{name, name + "@example.test"} }},
		{&segmentID, `INSERT INTO segments (created_by, name, sport_group, segment_type, visibility)
			VALUES ($1, $2, 'bike', 'standard', 'public') RETURNING id`, func() []any { return []any{userID, name} }},
		{&versionID, `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
			VALUES ($1, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $2) RETURNING id`,
			func() []any { return []any{segmentID, userID} }},
		{&activityID, `INSERT INTO activities (user_id, sport_type, title, started_at)
			VALUES ($1, 'cycling', 'Synthetic', '2026-05-14T09:30:00Z') RETURNING id`, func() []any { return []any{userID} }},
		{&gearID, `INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic bike', 'bike', 'bike') RETURNING id`,
			func() []any { return []any{userID} }},
	} {
		if err := db.Pool.QueryRow(ctx, insert.sql, insert.args()...).Scan(insert.into); err != nil {
			t.Fatalf("%s: %v", insert.sql, err)
		}
	}
	// Values no ranking of three traversals could give.
	const storedRank = 424242
	for i := range 3 {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s,
				is_reverse, sport_type, sub_type, gear_id, in_leaderboard, rank_overall, personal_rank, is_personal_best, is_segment_record)
			VALUES ($1, $2, $3, $4, '2026-05-14T09:30:00Z'::timestamptz + $5 * interval '1 minute', 70 - $5,
				false, 'cycling', 'mountain', $7, false, $6, 3, true, true)`,
			segmentID, versionID, activityID, userID, i, storedRank, gearID); err != nil {
			t.Fatal(err)
		}
	}

	// The queries run bound to the account, like those of a chat.
	ctx = dbaccount.As(ctx, userID)
	hidden := []string{"rank_overall", "is_personal_best", "personal_rank", "is_segment_record", "gear_id"}
	// shows fails if a result names a hidden column or holds the stored rank.
	shows := func(query string, rows []map[string]any) {
		t.Helper()
		encoded, err := json.Marshal(rows)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if strings.Contains(string(encoded), fmt.Sprint(storedRank)) {
			t.Errorf("%s returns the stored rank", query)
		}
		if strings.Contains(string(encoded), gearID) {
			t.Errorf("%s returns the stored gear", query)
		}
		for _, column := range hidden {
			if strings.Contains(string(encoded), `"`+column+`"`) {
				t.Errorf("%s returns %s", query, column)
			}
		}
	}

	external := WithAccess(ctx, ExternalAccess(uuid.NewString()))
	for _, access := range []context.Context{ctx, external} {
		for _, query := range append(wholeRowQueries("segment_efforts"),
			"SELECT a.*, to_jsonb(b) AS same FROM segment_efforts a JOIN segment_efforts b ON b.id = a.id",
			"SELECT (SELECT to_jsonb(se) FROM segment_efforts se ORDER BY se.id LIMIT 1) AS effort",
			"SELECT * FROM segment_efforts ORDER BY 15, 16, 17 -- the positions of the table",
		) {
			rows, _, err := sqlAgent.ExecuteSQL(access, query, userID, everyArea, 100)
			if err != nil || len(rows) == 0 {
				t.Errorf("%s: %d rows, %v", query, len(rows), err)
				continue
			}
			shows(query, rows)
		}

		// Naming a hidden column fails like any unknown one, wherever it stands.
		for _, column := range hidden {
			for _, query := range append(columnQueries("segment_efforts", column),
				"SELECT a.id FROM activities a WHERE EXISTS (SELECT FROM segment_efforts se WHERE se.activity_id = a.id AND se."+column+" IS NOT NULL)",
			) {
				rows, _, err := sqlAgent.ExecuteSQL(access, query, userID, everyArea, 100)
				if !errors.Is(err, sqlField) {
					t.Errorf("%s: %v, %v; want an invalid column", query, rows, err)
				}
			}
		}
	}
	// The table is reached by its plain name alone, and column lists that
	// rename by position are no part of free queries.
	for _, query := range []string{
		"SELECT rank_overall FROM public.segment_efforts",
		`SELECT rank_overall FROM "public"."segment_efforts"`,
		"SELECT c15 FROM segment_efforts AS se(c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15)",
	} {
		if rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100); err == nil {
			t.Errorf("%s was accepted: %v", query, rows)
		}
	}

	// A column the query names itself may be called like a hidden one.
	rows, _, err := sqlAgent.ExecuteSQL(ctx, `
		WITH ranked AS (
			SELECT elapsed_time_s, ROW_NUMBER() OVER (ORDER BY elapsed_time_s) AS rank_overall FROM segment_efforts
		)
		SELECT elapsed_time_s, rank_overall, rank_overall <= 3 AS personal_rank FROM ranked ORDER BY rank_overall`, userID, everyArea, 100)
	if err != nil || len(rows) != 3 || fmt.Sprint(rows[0]["rank_overall"], rows[0]["elapsed_time_s"], rows[2]["rank_overall"]) != "1 68 3" {
		t.Errorf("own column names: %v, %v", rows, err)
	}

	// The selection has no primary key, so the id does not stand for the other
	// columns in GROUP BY. The query is refused with the way out.
	const grouped = `
		SELECT se.id, se.started_at, se.elapsed_time_s, count(a.id) AS n
		FROM segment_efforts se JOIN activities a ON a.id = se.activity_id
		GROUP BY se.id, se.started_at`
	_, _, err = sqlAgent.ExecuteSQL(ctx, grouped, userID, everyArea, 100)
	if code, hint, counts := SQLDiagnostic(err); code != "sql_grouping" || !counts || !strings.Contains(hint, "in GROUP BY") {
		t.Errorf("incomplete GROUP BY: %q, %q, %t, %v", code, hint, counts, err)
	}
	if rows, _, err := sqlAgent.ExecuteSQL(ctx, grouped+", se.elapsed_time_s", userID, everyArea, 100); err != nil || len(rows) != 3 {
		t.Errorf("complete GROUP BY: %v, %v", rows, err)
	}

	// Order, row limit and the cap of the tool stay as the query has them.
	rows, more, err := sqlAgent.ExecuteSQL(ctx, `
		SELECT g.n, se.elapsed_time_s AS seconds FROM segment_efforts se CROSS JOIN (SELECT generate_series(1, 60) AS n) g
		ORDER BY se.elapsed_time_s DESC, 1 DESC LIMIT 150`, userID, everyArea, 100)
	if err != nil || len(rows) != 100 || !more || fmt.Sprint(rows[0]["seconds"], rows[59]["seconds"], rows[60]["seconds"]) != "70 70 69" {
		t.Errorf("ordered rows: %d, more %t, %v", len(rows), more, err)
	}
	rows, more, err = sqlAgent.ExecuteSQL(ctx, `SELECT elapsed_time_s FROM segment_efforts ORDER BY elapsed_time_s LIMIT 2`, userID, everyArea, 100)
	if err != nil || len(rows) != 2 || more || fmt.Sprint(rows[0]["elapsed_time_s"], rows[1]["elapsed_time_s"]) != "68 69" {
		t.Errorf("limited rows: %v, more %t, %v", rows, more, err)
	}
}
