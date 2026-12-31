package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// A column added to a table of sqlLimitedTables has to be put into one of its
// lists: shown to free queries or not.
func TestSQLAgentColumnsAreClassified(t *testing.T) {
	db := openSQLAgentTestDB(t)
	for table, columns := range sqlLimitedTables {
		if !TableWhitelist[table] {
			t.Errorf("%s is no table of free queries", table)
		}
		rows, err := db.Pool.Query(t.Context(), `
			SELECT column_name::text FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 ORDER BY 1`, table)
		if err != nil {
			t.Fatal(err)
		}
		var stored []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			stored = append(stored, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		listed := slices.Sorted(slices.Values(slices.Concat(columns.shown, columns.hidden)))
		if !slices.Equal(listed, stored) {
			t.Errorf("%s: sqlLimitedTables names %v, the table has %v", table, listed, stored)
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

	var userID, segmentID, versionID, activityID string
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
	} {
		if err := db.Pool.QueryRow(ctx, insert.sql, insert.args()...).Scan(insert.into); err != nil {
			t.Fatalf("%s: %v", insert.sql, err)
		}
	}
	t.Cleanup(func() {
		for _, sql := range []string{`DELETE FROM segment_efforts WHERE user_id = $1`, `DELETE FROM segments WHERE created_by = $1`, `DELETE FROM users WHERE id = $1`} {
			if _, err := db.Pool.Exec(context.Background(), sql, userID); err != nil {
				t.Error(err)
			}
		}
	})
	// Values no ranking of three traversals could give.
	const storedRank = 424242
	for i := range 3 {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s,
				is_reverse, sport_type, sub_type, in_leaderboard, rank_overall, personal_rank, is_personal_best, is_segment_record)
			VALUES ($1, $2, $3, $4, '2026-05-14T09:30:00Z'::timestamptz + $5 * interval '1 minute', 70 - $5,
				false, 'cycling', 'mountain', false, $6, 3, true, true)`,
			segmentID, versionID, activityID, userID, i, storedRank); err != nil {
			t.Fatal(err)
		}
	}

	// The queries run bound to the account, like those of a chat.
	ctx = dbaccount.As(ctx, userID)
	hidden := sqlLimitedTables["segment_efforts"].hidden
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
		for _, column := range hidden {
			if strings.Contains(string(encoded), `"`+column+`"`) {
				t.Errorf("%s returns %s", query, column)
			}
		}
	}

	for _, query := range []string{
		"SELECT * FROM segment_efforts",
		"SELECT se.* FROM segment_efforts se",
		"SELECT se::text AS effort FROM segment_efforts se",
		"SELECT to_jsonb(se) AS effort FROM segment_efforts se",
		"SELECT SUBSTRING(se::text FROM 1) AS effort FROM segment_efforts se",
		"SELECT row_to_json(se) AS effort FROM segment_efforts AS se",
		"SELECT to_jsonb(segment_efforts) AS effort FROM segment_efforts",
		"SELECT jsonb_agg(q) AS efforts FROM (SELECT * FROM segment_efforts) q",
		"SELECT * FROM (TABLE segment_efforts) efforts",
		"SELECT * FROM ONLY segment_efforts",
		`SELECT * FROM "segment_efforts"`,
		"WITH segment_efforts AS (SELECT * FROM segment_efforts) SELECT * FROM segment_efforts",
		"WITH mine AS MATERIALIZED (SELECT * FROM segment_efforts) SELECT to_json(mine) AS effort FROM mine",
		"SELECT a.*, to_jsonb(b) AS same FROM segment_efforts a JOIN segment_efforts b ON b.id = a.id",
		"SELECT (SELECT to_jsonb(se) FROM segment_efforts se ORDER BY se.id LIMIT 1) AS effort",
		"SELECT * FROM segment_efforts ORDER BY 15, 16, 17 -- the positions of the table",
	} {
		rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100)
		if err != nil || len(rows) == 0 {
			t.Errorf("%s: %d rows, %v", query, len(rows), err)
			continue
		}
		shows(query, rows)
	}

	// Naming a hidden column fails like any unknown one, wherever it stands.
	for _, column := range hidden {
		for _, query := range []string{
			"SELECT %s FROM segment_efforts",
			"SELECT se.%s FROM segment_efforts se",
			`SELECT "%s" FROM "segment_efforts"`,
			"SELECT id FROM segment_efforts WHERE %s IS NOT NULL",
			"SELECT id FROM segment_efforts ORDER BY %s",
			"SELECT max(v) AS v FROM (SELECT %s::text AS v FROM segment_efforts) q",
			"SELECT (SELECT max(%s::text) FROM segment_efforts) AS v",
			"SELECT TRIM('x' FROM %s::text) AS v FROM segment_efforts",
			"SELECT a.id FROM activities a WHERE EXISTS (SELECT FROM segment_efforts se WHERE se.activity_id = a.id AND se.%s IS NOT NULL)",
			"WITH mine AS (SELECT * FROM segment_efforts) SELECT %s FROM mine",
			"SELECT %s FROM ONLY segment_efforts",
			"SELECT id FROM segment_efforts -- columns\nWHERE %s IS NOT NULL -- end",
		} {
			query = fmt.Sprintf(query, column)
			rows, _, err := sqlAgent.ExecuteSQL(ctx, query, userID, everyArea, 100)
			if !errors.Is(err, sqlField) {
				t.Errorf("%s: %v, %v; want an invalid column", query, rows, err)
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
