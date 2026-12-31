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

// AccountTables returns the tables of the register that have an account
// column, sorted by name. only narrows them with a condition on the register
// row c and its tool limit l; empty means all.
func AccountTables(t testing.TB, pool *pgxpool.Pool, only string) []AccountTable {
	t.Helper()
	if only == "" {
		only = "true"
	}
	rows, err := pool.Query(t.Context(), `SELECT c.rel, c.col::text, coalesce(c.parent,''), coalesce(p.col::text,'')
        FROM skadia_rules.class c LEFT JOIN skadia_rules.tool_limit l USING (rel) LEFT JOIN skadia_rules.class p ON p.rel=c.parent
        WHERE c.col IS NOT NULL AND (`+only+`) ORDER BY c.rel`)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Rel, Col, Parent, ParentCol string }])
	if err != nil {
		t.Fatal(err)
	}
	tables := make([]AccountTable, len(found))
	for i, table := range found {
		col := pgx.Identifier{table.Col}.Sanitize()
		own := "t." + col + "::text = ANY($1)"
		if table.Parent != "" {
			if table.ParentCol == "" {
				t.Fatalf("%s: parent %s has no account column", table.Rel, table.Parent)
			}
			own = fmt.Sprintf("t.%s IN (SELECT id FROM %s WHERE %s::text = ANY($1))", col,
				pgx.Identifier{table.Parent}.Sanitize(), pgx.Identifier{table.ParentCol}.Sanitize())
		}
		tables[i] = AccountTable{table.Rel, fmt.Sprintf("SELECT %s, to_jsonb(t)::text FROM %s t WHERE %s",
			pgQuoteLiteral(table.Rel), pgx.Identifier{table.Rel}.Sanitize(), own)}
	}
	return tables
}

// SharedTables returns the tables of the register whose rows several accounts
// can reach, sorted by name. AccountRows returns all of their rows.
func SharedTables(t testing.TB, pool *pgxpool.Pool) []AccountTable {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT rel FROM skadia_rules.class WHERE kind='shared' ORDER BY rel`)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	tables := make([]AccountTable, len(found))
	for i, rel := range found {
		tables[i] = AccountTable{rel, fmt.Sprintf("SELECT %s, to_jsonb(t)::text FROM %s t WHERE $1::text[] IS NOT NULL",
			pgQuoteLiteral(rel), pgx.Identifier{rel}.Sanitize())}
	}
	return tables
}

// AccountRows returns the rows that the accounts have in the tables, as
// sorted JSON texts by table. A table without such a row has no entry.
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
