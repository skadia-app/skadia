package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// requestChunks returns the chunks and other child tables of parents, which
// are names of tables in the public schema.
func requestChunks(t *testing.T, tx pgx.Tx, parents []string) []string {
	t.Helper()
	return requestChunkNames(t, tx, parents, false)
}

// requestChunkRights returns the children of parents on which the request
// role holds any right, directly, through PUBLIC or through another role. A
// migration that grants on a hypertable must leave this list empty.
func requestChunkRights(t *testing.T, tx pgx.Tx, parents []string) []string {
	t.Helper()
	return requestChunkNames(t, tx, parents, true)
}

func requestChunkNames(t *testing.T, tx pgx.Tx, parents []string, heldOnly bool) []string {
	t.Helper()
	var chunks []string
	if err := tx.QueryRow(t.Context(), `
		WITH request AS (
			SELECT oid FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_request')
		)
		SELECT COALESCE(array_agg(i.inhrelid::regclass::text ORDER BY i.inhrelid::regclass::text), '{}')
		FROM pg_inherits AS i
		JOIN pg_class AS parent ON parent.oid = i.inhparent
		CROSS JOIN request
		WHERE parent.relnamespace = 'public'::regnamespace AND parent.relname::text = ANY($1::text[])
		  AND (NOT $2 OR has_any_column_privilege(request.oid, i.inhrelid, 'SELECT, INSERT, UPDATE, REFERENCES')
		       OR has_table_privilege(request.oid, i.inhrelid, 'DELETE, TRUNCATE, TRIGGER'))`,
		parents, heldOnly).Scan(&chunks); err != nil {
		t.Fatalf("list chunks: %v", err)
	}
	return chunks
}
