package testdb

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ReaderGrants reports SELECT and row security on application tables.
// With no names it checks the entire public schema, including unexpected grants.
func ReaderGrants(t testing.TB, pool *pgxpool.Pool, base string, tables ...string) (granted, protected map[string]bool) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT c.relname, c.relrowsecurity, has_table_privilege(r, c.oid, 'SELECT'),
		       has_any_column_privilege(r, c.oid, 'SELECT'),
		       NOT EXISTS (SELECT FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
		                   AND NOT has_column_privilege(r,c.oid,a.attnum,'SELECT')),
		       EXISTS (SELECT FROM timescaledb_information.hypertables h
		               WHERE h.hypertable_schema='public' AND h.hypertable_name=c.relname)
		FROM pg_class c CROSS JOIN public.skadia_db_role($1) r
		WHERE c.relnamespace='public'::regnamespace AND c.relkind IN ('r','p')
		  AND ($2::text[] IS NULL OR c.relname=ANY($2))
		  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_class'::regclass
		                  AND d.objid=c.oid AND d.deptype='e')
		ORDER BY c.relname`, base, tables)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	granted, protected = map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var table string
		var rls, whole, anyColumn, allColumns, series bool
		if err := rows.Scan(&table, &rls, &whole, &anyColumn, &allColumns, &series); err != nil {
			t.Fatal(err)
		}
		if anyColumn && !whole && (!rls || !series || !allColumns) {
			t.Fatalf("%s: incomplete SELECT on %s", base, table)
		}
		if anyColumn {
			granted[table] = true
		}
		protected[table] = rls
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return granted, protected
}
