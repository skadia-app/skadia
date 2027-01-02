package agent

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// sqlSpellings are queries with the stored tables that PostgreSQL reads in
// them.
var sqlSpellings = []struct {
	name, sql string
	tables    []string
	refused   bool // by the scanner
	invalid   bool // for the database
}{
	{name: "value continued on the next line", sql: "SELECT 'a'\n'b' AS v FROM tags", tables: []string{"tags"}},
	{name: "escape value continued on the next line", sql: "SELECT E'a'\n'\\'' AS v FROM tags --' FROM gear", tables: []string{"tags"}},
	{name: "escape value continued after a line comment", sql: "SELECT E'a' -- it's\n'\\'' AS v FROM tags --' FROM gear", tables: []string{"tags"}},
	{name: "escape value continued after a carriage return", sql: "SELECT E'a'\r'\\'' AS v FROM tags --' FROM gear", tables: []string{"tags"}},
	{name: "escape value continued twice", sql: "SELECT E'a'\n'b'\n'\\'' AS v FROM tags --' FROM gear", tables: []string{"tags"}},
	{name: "plain value keeps its backslash when continued", sql: "SELECT 'a'\n'\\' AS v FROM tags", tables: []string{"tags"}},
	{name: "value after a comma starts anew", sql: "SELECT E'a',\n'\\' AS v FROM tags", tables: []string{"tags"}},
	{name: "values on one line", sql: "SELECT E'a' 'b' AS v FROM tags", tables: []string{"tags"}, invalid: true},
	{name: "values around a block comment", sql: "SELECT E'a' /* c */\n'b' AS v FROM tags", tables: []string{"tags"}, invalid: true},
	{name: "bit, hexadecimal and national values", sql: `SELECT B'01', x'1F', N'\' AS n FROM tags`, tables: []string{"tags"}},
	{name: "unicode value with an unfinished escape", sql: `SELECT U&'\0041\' AS v FROM tags`, tables: []string{"tags"}, invalid: true},
	{name: "unicode value with an escape", sql: `SELECT U&'\0041' AS v FROM tags`, tables: []string{"tags"}},
	{name: "name that ends in a prefix letter", sql: `SELECT date'2026-01-01' AS v FROM tags`, tables: []string{"tags"}},
	{name: "unicode name", sql: `SELECT 1 AS U&"\0041" FROM tags`, refused: true},
	{name: "unicode name after a dot", sql: `SELECT t.U&"n\0061me" FROM tags t`, refused: true},

	{name: "dollar value with an inner tag", sql: `SELECT $a$ $b$ ' $$ $a$ AS v FROM tags`, tables: []string{"tags"}},
	{name: "dollar value with a tag beyond ascii", sql: `SELECT $ä$ FROM gear $ä$ AS v FROM tags`, tables: []string{"tags"}},
	{name: "dollar signs inside a name", sql: `SELECT 1 AS a$b$ FROM tags -- $b$`, tables: []string{"tags"}},
	{name: "dollar sign alone", sql: `SELECT $ FROM tags`, refused: true, invalid: true},
	{name: "dollar tag with a leading digit", sql: `SELECT $1a$ x $1a$ FROM tags`, refused: true, invalid: true},

	{name: "no-break space begins a name", sql: "SELECT 1 AS \u00a0$$ FROM tags --$$ FROM gear", tables: []string{"tags"}},
	{name: "no-break space inside a name", sql: "SELECT 1 AS a\u00a0b FROM tags", tables: []string{"tags"}},
	{name: "no-break space after a keyword", sql: "SELECT 1 FROM\u00a0tags"},
	{name: "next line character inside a name", sql: "SELECT 1 AS a\u0085b FROM tags", tables: []string{"tags"}},
	{name: "line separator does not end a comment", sql: "SELECT 1 FROM tags -- a\u2028, gear", tables: []string{"tags"}},
	{name: "vertical tab and form feed", sql: "SELECT 1\vFROM\ftags", tables: []string{"tags"}},
	{name: "name beyond ascii", sql: `SELECT 1 AS größe FROM tags`, tables: []string{"tags"}},
	{name: "invalid encoding", sql: "SELECT '\xff' AS v FROM tags", refused: true, invalid: true},
	{name: "zero byte", sql: "SELECT 1 FROM tags\x00", refused: true, invalid: true},
	{name: "control character", sql: "SELECT 1 \x01 FROM tags", refused: true, invalid: true},
	{name: "backslash outside a value", sql: `SELECT 1 \ FROM tags`, refused: true, invalid: true},

	{name: "nested block comments", sql: `SELECT 1 /* a /* b */ FROM gear */ FROM tags`, tables: []string{"tags"}},
	{name: "block comment with adjoining marks", sql: `SELECT 1 /*/ FROM gear /**/ */ FROM tags`, tables: []string{"tags"}},
	{name: "comment right after an operator", sql: "SELECT 1 +--/*\n1 FROM tags --*/", tables: []string{"tags"}},
	{name: "block comment right after an operator", sql: `SELECT 1 */* - */2 FROM tags`, tables: []string{"tags"}},

	{name: "number forms", sql: `SELECT .5, 1., 1.5e-3, 1_000, 0x1F, 0b01, 0o17 FROM tags`, tables: []string{"tags"}},
	{name: "number right after a keyword", sql: `SELECT.5 AS v FROM tags`, tables: []string{"tags"}},
	{name: "word right after a number", sql: `SELECT 1FROM tags`, refused: true, invalid: true},
	{name: "word right after a decimal point", sql: `SELECT 1.FROM tags`, refused: true, invalid: true},
	{name: "unfinished exponent", sql: `SELECT 1e FROM tags`, refused: true, invalid: true},

	{name: "space around the dot", sql: `SELECT t . name FROM public . tags AS t`, tables: []string{"public.tags"}},
	{name: "comment around the dot", sql: "SELECT 1 FROM public/* a */.-- b\ntags", tables: []string{"public.tags"}},
	{name: "keyword as a column of a record", sql: `SELECT (q) . from FROM (SELECT 1 AS "from" FROM tags) q`, tables: []string{"tags"}},
	{name: "quoted name with a dot", sql: `WITH "public.gear" AS (SELECT 1 FROM tags) SELECT 1 FROM public.gear, "public.gear"`, tables: []string{"tags", "public.gear"}},
	{name: "quoted name with a quote", sql: `SELECT 1 AS "a""b" FROM tags`, tables: []string{"tags"}},
	{name: "empty quoted name", sql: `SELECT 1 AS "" FROM tags`, refused: true, invalid: true},

	{name: "result named with", sql: `SELECT 1 AS with FROM tags`, tables: []string{"tags"}},
	{name: "result named from", sql: `SELECT 1 AS from, 2 AS join FROM tags`, tables: []string{"tags"}},
	{name: "result named table", sql: `SELECT 1 AS table, 2 AS lateral FROM tags`, tables: []string{"tags"}},
	{name: "result named union in a recursive query", sql: `WITH RECURSIVE r AS (SELECT 1 AS union FROM tags UNION ALL SELECT 2 FROM r, gear WHERE false) SELECT 1 FROM r`, tables: []string{"tags", "gear"}},
	{name: "query named recursive", sql: `WITH recursive AS (SELECT count(*) AS n FROM gear) SELECT n FROM recursive, tags`, tables: []string{"gear", "tags"}},
	{name: "query named recursive with columns", sql: `WITH recursive (n) AS (SELECT count(*) FROM gear) SELECT n FROM recursive`, tables: []string{"gear"}},
	{name: "recursive query named recursive", sql: `WITH RECURSIVE recursive AS (SELECT 1 AS n FROM gear UNION SELECT n FROM recursive) SELECT n FROM recursive`, tables: []string{"gear"}},
	{name: "inner query named recursive", sql: `WITH "recursive" AS (SELECT 1 FROM tags) SELECT 1 FROM (WITH recursive AS (SELECT 1 FROM gear) SELECT 1 FROM recursive) q, "recursive"`, tables: []string{"tags", "gear"}},
	{name: "quoted query named recursive", sql: `WITH "recursive" AS (SELECT 1 FROM gear) SELECT 1 FROM recursive`, tables: []string{"gear"}},
	{name: "query named like a clause", sql: `WITH "order" AS (SELECT 1 FROM gear) SELECT 1 FROM "order", tags`, tables: []string{"gear", "tags"}},
	{name: "named query inside parentheses", sql: `SELECT (WITH q AS (SELECT 1 FROM tags) SELECT count(*) FROM q) FROM gear`, tables: []string{"tags", "gear"}},
	{name: "time zone type", sql: `SELECT now()::timestamp with time zone FROM tags`, tables: []string{"tags"}},
	{name: "first rows with ties", sql: `SELECT 1 FROM (SELECT id FROM tags ORDER BY id FETCH FIRST 1 ROW WITH TIES) q, gear`, tables: []string{"tags", "gear"}},
	{name: "table command with parentheses", sql: `WITH q AS (TABLE ONLY (gear)) SELECT 1 FROM q, tags`, tables: []string{"gear", "tags"}},
	{name: "aggregate of the outer query in a join", sql: `SELECT (SELECT count(*) FROM tags t JOIN gear g ON percentile_cont(0.5) WITHIN GROUP (ORDER BY length(o.name)) > 1, devices d) FROM segments o`,
		tables: []string{"tags", "gear", "devices", "segments"}},
	{name: "table alias named within", sql: `SELECT 1 FROM tags within GROUP BY id, name`, tables: []string{"tags"}},
}

// The rule covers user_id followed by =, however the name is written.
func TestValidateSQLReadsUserIDComparison(t *testing.T) {
	for sql, want := range map[string]error{
		`SELECT 1 FROM gear g JOIN tags t ON g.user_id = t.id`:                    sqlOperation,
		"SELECT 1 FROM gear g JOIN tags t ON g.user_id\v= t.id":                   sqlOperation,
		`SELECT 1 FROM gear g JOIN tags t ON g.user_id /* owner */ = t.id`:        sqlOperation,
		`SELECT 1 FROM gear g JOIN tags t ON g."user_id" = t.id`:                  sqlOperation,
		`SELECT 1 FROM gear g JOIN tags t ON g . user_id = t.id`:                  sqlOperation,
		`SELECT count(DISTINCT user_id) AS n FROM gear WHERE user_id IS NOT NULL`: nil,
		`SELECT "my user_id" = 'a' AS same FROM (SELECT 'a' AS "my user_id") q`:   nil,
	} {
		if err := ValidateSQL(sql); err != want {
			t.Errorf("%s: %v, want %v", sql, err, want)
		}
	}
}

func TestScanSQLTableNamedLikeAClause(t *testing.T) {
	got, err := AnalyzeSQL(`SELECT 1 FROM "order", tags JOIN "window" w ON true WHERE true`)
	if want := []string{"order", "tags", "window"}; err != nil || !slices.Equal(got.Tables, want) {
		t.Errorf("reads %v, %v, want %v", got.Tables, err, want)
	}
}

func TestScanSQLFields(t *testing.T) {
	scan, err := scanSQL(`SELECT a.Title, (b) . /* c.d */ "E.f""G" . h, i[1].J, k.*, 1.5, 'l.m', n FROM o -- p.q`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := scan.fields(), []string{"title", `E.f"G`, "h", "j", "5"}; !slices.Equal(got, want) {
		t.Errorf("fields %q, want %q", got, want)
	}
}

func TestScanSQLSpellings(t *testing.T) {
	for _, tc := range sqlSpellings {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AnalyzeSQL(tc.sql)
			if (err != nil) != tc.refused || got.MultiStatement {
				t.Fatalf("%q: %+v, %v", tc.sql, got, err)
			}
			if !slices.Equal(got.Tables, tc.tables) {
				t.Errorf("%q reads %v, want %v", tc.sql, got.Tables, tc.tables)
			}
		})
	}
}

// The expectations above are what the database itself reads.
func TestScanSQLSpellingsMatchDatabase(t *testing.T) {
	tx, err := testdb.Open(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, tc := range sqlSpellings {
		t.Run(tc.name, func(t *testing.T) {
			tables, err := databaseTables(t, tx, tc.sql)
			if (err != nil) != tc.invalid {
				t.Fatalf("%q: the database says %v", tc.sql, err)
			}
			if tc.refused || tc.invalid {
				return
			}
			var want []string
			for _, table := range tc.tables {
				want = append(want, strings.TrimPrefix(table, "public."))
			}
			slices.Sort(want)
			if !slices.Equal(tables, want) {
				t.Errorf("%q: the database reads %v, want %v", tc.sql, tables, want)
			}
		})
	}
}

// databaseTables returns the tables the database finds in a query. It stores
// the query as a view and reads what the view depends on.
func databaseTables(t *testing.T, tx pgx.Tx, sql string) ([]string, error) {
	t.Helper()
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Rollback(t.Context())
	if _, err := attempt.Exec(t.Context(), "CREATE TEMP VIEW spelling AS SELECT 1 AS one FROM ("+sql+"\n) query"); err != nil {
		return nil, err
	}
	var tables []string
	err = attempt.QueryRow(t.Context(), `
		SELECT COALESCE(array_agg(DISTINCT c.relname::text ORDER BY c.relname::text), '{}')
		FROM pg_rewrite r JOIN pg_depend d ON d.classid = 'pg_rewrite'::regclass AND d.objid = r.oid
		JOIN pg_class c ON d.refclassid = 'pg_class'::regclass AND c.oid = d.refobjid
		WHERE r.ev_class = 'spelling'::regclass AND c.oid <> r.ev_class`).Scan(&tables)
	if err != nil {
		t.Fatal(err)
	}
	return tables, nil
}

// scanSQL relies on this setting, so free queries run only with it.
func TestSQLAgentNeedsStandardStrings(t *testing.T) {
	for value, runs := range map[string]bool{"on": true, "off": false} {
		db := openSQLAgentTestDB(t)
		dsn, err := url.Parse(testdb.ReadonlyDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		options := dsn.Query()
		options.Set("standard_conforming_strings", value)
		dsn.RawQuery = options.Encode()
		db.ReadonlyPool.Close()
		if err := db.OpenReadonly(t.Context(), dsn.String()); err != nil {
			t.Fatal(err)
		}
		rows, _, err := NewSQLAgent(db).ExecuteSQL(t.Context(), "SELECT 1 AS one", uuid.NewString(), everyArea, 1)
		if runs && (err != nil || len(rows) != 1) || !runs && (err == nil || !strings.Contains(err.Error(), "standard_conforming_strings")) {
			t.Errorf("%s: %v, %v", value, rows, err)
		}
	}
}
