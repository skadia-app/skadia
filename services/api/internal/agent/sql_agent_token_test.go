package agent

import (
	"reflect"
	"testing"
)

func TestAnalyzeSQLTokenizer(t *testing.T) {
	tests := []struct {
		name           string
		sql            string
		wantTables     []string
		wantCTEs       []string
		wantMultiStmt  bool
		wantTokenError bool
	}{
		{name: "simple select", sql: `SELECT * FROM activities`, wantTables: []string{"activities"}},
		{name: "join", sql: `SELECT * FROM activities a JOIN gear g ON g.id = a.gear_id`, wantTables: []string{"activities", "gear"}},
		{name: "comma separated from", sql: `SELECT * FROM activities a, users u WHERE u.id = a.user_id`, wantTables: []string{"activities", "users"}},
		{name: "comma after join expression", sql: `SELECT * FROM activities a JOIN gear g ON true, users u`, wantTables: []string{"activities", "gear", "users"}},
		{name: "multi statement", sql: `SELECT 1; SELECT 2`, wantMultiStmt: true},
		{name: "semicolon in string", sql: `SELECT ';' AS semi FROM activities`, wantTables: []string{"activities"}},
		{name: "dollar quoted block", sql: `SELECT $$;$$ AS semi FROM activities`, wantTables: []string{"activities"}},
		{name: "tagged dollar quote", sql: `SELECT $tag$; FROM users$tag$ AS s FROM activities`, wantTables: []string{"activities"}},
		{name: "identifier with dollars does not open dollar quote (C1)", sql: `SELECT a$$ ; SELECT * FROM activity_streams -- $$`, wantTables: []string{"activity_streams"}, wantMultiStmt: true},
		{name: "escape string backslash quote (C2)", sql: `SELECT E'foo\'bar'; SELECT * FROM users`, wantTables: []string{"users"}, wantMultiStmt: true},
		{name: "escape string double backslash before quote (C2)", sql: `SELECT E'foo\\' FROM activities`, wantTables: []string{"activities"}},
		{name: "unterminated string literal (C2)", sql: `SELECT 'unterminated FROM activities`, wantTokenError: true},
		{name: "unterminated escape string (C2)", sql: `SELECT E'unterminated\'`, wantTokenError: true},
		{name: "unterminated dollar quote", sql: `SELECT $tag$unterminated`, wantTokenError: true},
		{name: "unterminated quoted identifier (C3)", sql: `SELECT "unterminated FROM activities`, wantTokenError: true},
		{name: "quoted identifier adjacent to FROM (C3)", sql: `SELECT * FROM"activity_streams"`, wantTables: []string{"activity_streams"}},
		{name: "quoted identifier containing comment markers (C3)", sql: `SELECT "--", "/*not a comment*/", '''' FROM activities`, wantTables: []string{"activities"}},
		{name: "schema qualified quoted identifier (C3)", sql: `SELECT * FROM "public"."users"`, wantTables: []string{"public.users"}},
		{name: "line comment stripped", sql: "-- FROM gear\nSELECT * FROM activities", wantTables: []string{"activities"}},
		{name: "block comment stripped", sql: "/* FROM gear */ SELECT * FROM activities", wantTables: []string{"activities"}},
		{name: "nested block comment stripped", sql: "/* outer /* inner FROM users */ still comment */ SELECT * FROM activities", wantTables: []string{"activities"}},
		{name: "unterminated nested block comment", sql: "/* outer /* inner */ SELECT * FROM activities", wantTokenError: true},
		{name: "cte exempted", sql: `WITH recent AS (SELECT * FROM activities) SELECT * FROM recent`, wantTables: []string{"activities"}, wantCTEs: []string{"recent"}},
		{name: "cte self shadowing caught (C4)", sql: `WITH activity_streams AS (SELECT * FROM activity_streams) SELECT * FROM activity_streams`, wantTables: []string{"activity_streams"}, wantCTEs: []string{"activity_streams"}},
		{name: "cte forward reference caught (C4)", sql: `WITH a AS (SELECT * FROM b), b AS (SELECT * FROM activities) SELECT * FROM a`, wantTables: []string{"b", "activities"}, wantCTEs: []string{"a", "b"}},
		{name: "recursive cte base term shadowing caught (C4)", sql: `WITH RECURSIVE users AS (SELECT * FROM users UNION ALL SELECT * FROM users WHERE false) SELECT * FROM users`, wantTables: []string{"users"}, wantCTEs: []string{"users"}},
		{name: "recursive cte valid", sql: `WITH RECURSIVE r (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 5) SELECT * FROM r`, wantCTEs: []string{"r"}},
		{name: "cte column list and materialized", sql: `WITH a (id) AS MATERIALIZED (SELECT id FROM activities), b AS NOT MATERIALIZED (SELECT id FROM a) SELECT * FROM b`, wantTables: []string{"activities"}, wantCTEs: []string{"a", "b"}},
		{name: "nested cte does not leak to outer scope (C4)", sql: `SELECT * FROM (WITH users AS (SELECT 1) SELECT * FROM users) t, users u`, wantTables: []string{"users"}, wantCTEs: []string{"users"}},
		{name: "parenthesized join caught (C5)", sql: `SELECT * FROM (activity_streams CROSS JOIN activities)`, wantTables: []string{"activity_streams", "activities"}},
		{name: "nested parenthesized join caught (C5)", sql: `SELECT * FROM ((activity_streams JOIN activities ON true) CROSS JOIN gear)`, wantTables: []string{"activity_streams", "activities", "gear"}},
		{name: "table keyword in subquery caught (C5)", sql: `SELECT * FROM (TABLE activity_streams) x`, wantTables: []string{"activity_streams"}},
		{name: "table keyword in union caught (C5)", sql: `SELECT id FROM activities UNION TABLE activity_streams`, wantTables: []string{"activities", "activity_streams"}},
		{name: "subquery skipped", sql: `SELECT * FROM (SELECT * FROM activities) AS t`, wantTables: []string{"activities"}},
		{name: "lateral join parsed", sql: `SELECT * FROM activities a JOIN LATERAL (SELECT * FROM gear g WHERE g.id = a.gear_id) x ON true`, wantTables: []string{"activities", "gear"}},
		{name: "union", sql: `SELECT * FROM activities UNION SELECT * FROM gear`, wantTables: []string{"activities", "gear"}},
		{name: "case insensitive", sql: " select * \n FrOm activities \t JoIn gear on true ", wantTables: []string{"activities", "gear"}},
		{name: "utf8 rune handling without byte splitting", sql: "SELECT title AS \u00e0_label FROM\u00a0activities", wantTables: []string{"activities"}},
		{name: "carriage return terminates line comment (C4)", sql: "SELECT 1 --x\r, (SELECT count(*) FROM users)", wantTables: []string{"users"}},
		{name: "unicode escaped quoted identifier rejected (C1)", sql: `SELECT U&"set\005fconfig"('role','none',true)`, wantTokenError: true},
		{name: "quoted uppercase CTE does not shadow lowercase table (H1)", sql: `WITH "USERS" AS (SELECT 1) SELECT * FROM users`, wantTables: []string{"users"}, wantCTEs: []string{"USERS"}},
		{name: "kelvin character CTE does not shadow ascii table (H1)", sql: "WITH activity_trac\u212As AS (SELECT 1) SELECT * FROM activity_tracks", wantTables: []string{"activity_tracks"}, wantCTEs: []string{"activity_trac\u212as"}},
		{name: "extract from a zoned time", sql: `SELECT extract(year FROM a.started_at::timestamp with time zone), extract(epoch FROM timestamp with time zone '2026-01-01') FROM activities a`, wantTables: []string{"activities"}},
		{name: "extract argument", sql: `SELECT EXTRACT(YEAR FROM a.started_at), count(*) FROM activities a GROUP BY extract(year from a.started_at)`, wantTables: []string{"activities"}},
		{name: "substring argument", sql: `SELECT SUBSTRING(name FROM 2 FOR 3), substring('abc' from 2) FROM tags`, wantTables: []string{"tags"}},
		{name: "trim argument", sql: `SELECT TRIM('a' FROM name), trim(BOTH FROM name) FROM tags`, wantTables: []string{"tags"}},
		{name: "overlay argument", sql: `SELECT OVERLAY(name PLACING 'x' FROM 2 FOR 1) FROM tags`, wantTables: []string{"tags"}},
		{name: "argument from subquery", sql: `SELECT EXTRACT(YEAR FROM (SELECT max(started_at) FROM activities))`, wantTables: []string{"activities"}},
		{name: "subquery before argument", sql: `SELECT SUBSTRING((SELECT name FROM users) FROM 2) FROM tags`, wantTables: []string{"users", "tags"}},
		{name: "argument in a named query", sql: `WITH y AS (SELECT EXTRACT(YEAR FROM started_at) AS year FROM activities) SELECT year FROM y`, wantTables: []string{"activities"}, wantCTEs: []string{"y"}},
		{name: "second from in a call names a source", sql: `SELECT TRIM(a FROM b FROM users)`, wantTables: []string{"users"}},
		{name: "query without own parentheses", sql: `SELECT EXTRACT(SELECT 1 FROM users)`, wantTables: []string{"users"}},
		{name: "from after select in a call", sql: `SELECT TRIM(a FROM SELECT 1 FROM users)`, wantTables: []string{"select", "users"}},
		{name: "other calls have no argument from", sql: `SELECT lower(name FROM users)`, wantTables: []string{"users"}},
		{name: "qualified call has no argument from", sql: `SELECT x. trim(name FROM users)`, wantTables: []string{"users"}},
		{name: "quoted call has no argument from", sql: `SELECT "trim"(name FROM users)`, wantTables: []string{"users"}},
		{name: "distinct from in a call", sql: `SELECT TRIM(CASE WHEN a.user_id IS NOT DISTINCT FROM b.user_id THEN 'x' END) FROM activities a, gear b`, wantTables: []string{"b.user_id", "activities", "gear"}},
		{name: "distinct from stays a source", sql: `SELECT 1 FROM activities a JOIN gear g ON a.user_id IS NOT DISTINCT FROM g.user_id`, wantTables: []string{"activities", "gear", "g.user_id"}},
		{name: "table functions", sql: `SELECT * FROM generate_series(1, 5) AS n, UNNEST(ARRAY[1, 2]) u, LATERAL jsonb_array_elements('[]') e`},
		{name: "table function joined to tables", sql: `SELECT * FROM generate_series(1, 5) n JOIN activities a ON true, gear`, wantTables: []string{"activities", "gear"}},
		{name: "table function in parentheses", sql: `SELECT * FROM (generate_series(1, 5) n CROSS JOIN users)`, wantTables: []string{"users"}},
		{name: "query inside a table function", sql: `SELECT * FROM unnest(ARRAY(SELECT id FROM users)) u`, wantTables: []string{"users"}},
		{name: "table function with ordinality", sql: `SELECT * FROM unnest(ARRAY[1]) WITH ORDINALITY AS u, users`, wantTables: []string{"users"}},
		{name: "function name without a call", sql: `SELECT * FROM unnest`, wantTables: []string{"unnest"}},
		{name: "quoted function name", sql: `SELECT * FROM "unnest"(ARRAY[1])`, wantTables: []string{"unnest"}},
		{name: "other function as source", sql: `SELECT * FROM regexp_matches('a', 'a')`, wantTables: []string{"regexp_matches"}},
		{name: "table command names a table", sql: `TABLE unnest`, wantTables: []string{"unnest"}},
		{name: "unbalanced parens", sql: `SELECT * FROM (activities`, wantTokenError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := AnalyzeSQL(tt.sql)
			if tt.wantTokenError {
				if err == nil {
					t.Fatal("AnalyzeSQL returned nil error")
				}
				return
			}
			if err != nil {
				t.Fatalf("AnalyzeSQL: %v", err)
			}
			if got.MultiStatement != tt.wantMultiStmt {
				t.Fatalf("MultiStatement = %v, want %v", got.MultiStatement, tt.wantMultiStmt)
			}
			if !reflect.DeepEqual(got.Tables, tt.wantTables) {
				t.Fatalf("Tables = %#v, want %#v", got.Tables, tt.wantTables)
			}
			if !reflect.DeepEqual(got.CTENames, tt.wantCTEs) {
				t.Fatalf("CTENames = %#v, want %#v", got.CTENames, tt.wantCTEs)
			}
		})
	}
}
