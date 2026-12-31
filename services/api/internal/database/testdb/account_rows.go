package testdb

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AccountTable is a table of the register whose rows belong to an account,
// through a column of its own or through its parent.
type AccountTable struct {
	Rel  string
	rows string // selects the table name and the rows of the accounts in $1
}

// rowColumns selects the columns of the table c.rel. A geometry stays the text
// that the database prints: its form in JSON takes many times as long.
const rowColumns = `(SELECT string_agg(format(CASE WHEN a.atttypid=to_regtype('geometry') THEN '%1$I::text AS %1$I' ELSE '%1$I' END, a.attname), ', ' ORDER BY a.attnum)
        FROM pg_attribute a WHERE a.attrelid=to_regclass(c.rel) AND a.attnum>0 AND NOT a.attisdropped)`

// AccountTables returns the tables of the register that have an account
// column, sorted by name. only narrows them with a condition on the register
// row c and its tool limit l; empty means all.
func AccountTables(t testing.TB, pool *pgxpool.Pool, only string) []AccountTable {
	t.Helper()
	if only == "" {
		only = "true"
	}
	rows, err := pool.Query(t.Context(), `SELECT c.rel, `+rowColumns+`, c.col::text, coalesce(c.parent,''), coalesce(p.col::text,'')
        FROM skadia_rules.class c LEFT JOIN skadia_rules.tool_limit l USING (rel) LEFT JOIN skadia_rules.class p ON p.rel=c.parent
        WHERE c.col IS NOT NULL AND (`+only+`) ORDER BY c.rel`)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Rel, Columns, Col, Parent, ParentCol string }])
	if err != nil {
		t.Fatal(err)
	}
	tables := make([]AccountTable, len(found))
	for i, table := range found {
		col := pgx.Identifier{table.Col}.Sanitize()
		own := "coalesce(t." + col + "::text, '') = ANY($1)"
		if table.Parent != "" {
			if table.ParentCol == "" {
				t.Fatalf("%s: parent %s has no account column", table.Rel, table.Parent)
			}
			own = fmt.Sprintf("t.%s IN (SELECT id FROM %s WHERE %s::text = ANY($1))", col,
				pgx.Identifier{table.Parent}.Sanitize(), pgx.Identifier{table.ParentCol}.Sanitize())
		}
		tables[i] = AccountTable{table.Rel, fmt.Sprintf("SELECT %s, to_jsonb(t)::text FROM (SELECT %s FROM %s) t WHERE %s",
			pgQuoteLiteral(table.Rel), table.Columns, pgx.Identifier{table.Rel}.Sanitize(), own)}
	}
	return tables
}

// WholeTables returns the tables of these kinds in the register, sorted by
// name: "shared" for rows that several accounts can reach, "catalog" and
// "system" for the data and the settings of the installation. AccountRows
// returns all of their rows. Tables of an extension are left out.
func WholeTables(t testing.TB, pool *pgxpool.Pool, kinds ...string) []AccountTable {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT c.rel, `+rowColumns+` FROM skadia_rules.class c JOIN pg_class p ON p.oid=to_regclass(c.rel) AND p.relkind IN ('r','p')
        WHERE c.kind=ANY($1) AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_class'::regclass AND d.objid=p.oid AND d.deptype='e') ORDER BY c.rel`, kinds)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Rel, Columns string }])
	if err != nil {
		t.Fatal(err)
	}
	tables := make([]AccountTable, len(found))
	for i, table := range found {
		tables[i] = AccountTable{table.Rel, fmt.Sprintf("SELECT %s, to_jsonb(t)::text FROM (SELECT %s FROM %s) t WHERE $1::text[] IS NOT NULL",
			pgQuoteLiteral(table.Rel), table.Columns, pgx.Identifier(strings.Split(table.Rel, ".")).Sanitize())}
	}
	return tables
}

// AccountRows returns the rows that the accounts have in the tables, as
// sorted JSON texts by table. A table without such a row has no entry. The
// account "" stands for the rows that name none.
func AccountRows(t testing.TB, pool *pgxpool.Pool, tables []AccountTable, accounts ...string) map[string][]string {
	t.Helper()
	selects := make([]string, len(tables))
	for i, table := range tables {
		selects[i] = table.rows
	}
	rows, err := pool.Query(t.Context(), strings.Join(selects, " UNION ALL "), accounts)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	var rel, row string
	if _, err = pgx.ForEachRow(rows, []any{&rel, &row}, func() error {
		found[rel] = append(found[rel], row)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, list := range found {
		slices.Sort(list)
	}
	return found
}
