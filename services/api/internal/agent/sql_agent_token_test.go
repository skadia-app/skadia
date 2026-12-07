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
