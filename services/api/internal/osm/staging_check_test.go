package osm

import (
	"context"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestStagingLocksIncludeEmptyTablesAndNullableColumns(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	run := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	const schema = "staging_shape"
	run("CREATE SCHEMA " + schema)
	for table, cols := range stagingColumns() {
		run("CREATE TABLE " + schema + "." + table + " (" + strings.Join(cols, " text,") + " text)")
	}
	if err := lockStaging(ctx, tx, schema); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"ALTER TABLE staging_shape.osm_ways DROP COLUMN surface", "DROP TABLE staging_shape.osm_piste_areas"} {
		run("SAVEPOINT damage")
		run(change)
		if err := lockStaging(ctx, tx, schema); err == nil {
			t.Errorf("accepted %s", change)
		}
		run("ROLLBACK TO damage")
	}
}
