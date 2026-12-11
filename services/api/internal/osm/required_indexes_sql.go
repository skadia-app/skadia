package osm

import (
	"fmt"
	"strings"
)

// RequiredIndexesSQL renders a psql script that builds the required indexes
// missing in the public schema with plain CREATE INDEX. It defines one
// session-local procedure and calls it once per registry entry. Like
// EnsureRequiredIndexes the procedure skips tables that do not exist and
// entries an equivalent valid index already satisfies (a unique index also
// serves a non-unique entry), and rebuilds an invalid index under the
// entry's name; the script pins the search path first. A missing column,
// type or operator class raises a notice and a unique index over duplicate
// values a warning; neither stops the script. The committed copy
// (required_indexes.sql) can be run by hand with psql; `api ensure-osm-indexes
// -print-sql` prints the same script.
func RequiredIndexesSQL() string {
	return renderRequiredIndexesSQL("public", requiredIndexes)
}

func renderRequiredIndexesSQL(schema string, entries []RequiredIndex) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	var sb strings.Builder
	sb.WriteString(`-- Code generated from services/api/internal/osm/required_indexes.go; DO NOT EDIT.
-- Regenerate: cd services/api && go test ./internal/osm -run TestRequiredIndexesSQLFile -update
--
-- Builds the required indexes of the OSM tables that are missing. Tables
-- that do not exist and indexes with an equivalent valid index under any
-- name are skipped.

-- Index definitions name types and operator classes unqualified.
DO $osm_index$ BEGIN
  PERFORM set_config('search_path', (` + strings.TrimPrefix(indexSearchPathSQL, "SELECT ") + `), false);
END $osm_index$;

CREATE OR REPLACE PROCEDURE pg_temp.skadia_ensure_osm_index(
  p_schema text, p_table text, p_name text, p_unique boolean, p_body text)
LANGUAGE plpgsql AS $osm_index$
DECLARE
  rel regclass := to_regclass(quote_ident(p_schema) || '.' || quote_ident(p_table));
BEGIN
  IF rel IS NULL THEN
    RETURN;
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_index i
    WHERE i.indrelid = rel AND i.indisvalid AND (i.indisunique OR NOT p_unique)
      AND ` + indexBodySQL("i.indexrelid") + ` = p_body
  ) THEN
    RETURN;
  END IF;
  IF EXISTS (
    SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
    WHERE i.indrelid = rel AND c.relname = p_name AND NOT i.indisvalid
  ) THEN
    RAISE NOTICE 'dropping invalid index % on %', p_name, p_table;
    EXECUTE format('DROP INDEX %I.%I', p_schema, p_name);
  END IF;
  RAISE NOTICE 'building index % on %', p_name, p_table;
  EXECUTE format('CREATE %sINDEX IF NOT EXISTS %I ON %I.%I %s',
    CASE WHEN p_unique THEN 'UNIQUE ' ELSE '' END, p_name, p_schema, p_table, p_body);
EXCEPTION
  WHEN undefined_column OR undefined_object THEN
    RAISE NOTICE 'index % on % not built, a column, type or operator class is missing: %', p_name, p_table, SQLERRM;
  WHEN unique_violation THEN
    RAISE WARNING 'index % on % not built, the table holds duplicate values; deduplicate and run this script again: %', p_name, p_table, SQLERRM;
END
$osm_index$;

`)
	for _, ix := range entries {
		fmt.Fprintf(&sb, "CALL pg_temp.skadia_ensure_osm_index(%s, %s, %s, %t, %s);\n",
			quote(schema), quote(ix.Table), quote(ix.Name), ix.Unique, quote(ix.Body))
	}
	return sb.String()
}
