package osm

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestStagingSchemaName(t *testing.T) {
	if got, err := StagingSchema("test-area-1"); err != nil || got != "staging_test_area_1" {
		t.Fatalf("StagingSchema = %q, %v", got, err)
	}
	if _, err := StagingSchema("bad;name"); err == nil {
		t.Fatal("a name that is not a plain identifier must fail")
	}
}

func schemaExists(t *testing.T, p *Pipeline, name string) bool {
	t.Helper()
	var ok bool
	if err := p.Pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// The staging schemas a killed import leaves behind are dropped by the
// removal of the region and by the sweep at the start of a run.
func TestDropStagingSchemas(t *testing.T) {
	pool := testdb.Open(t)
	p := &Pipeline{Pool: pool, DataDir: t.TempDir()}
	ctx := context.Background()
	for _, n := range []string{"staging_test_drop_one", "staging_test_drop_two"} {
		if _, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+n); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+n+".planet_osm_nodes (id bigint)"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+n+" CASCADE") })
	}

	if err := p.DropStagingSchema(ctx, "test-drop-one"); err != nil {
		t.Fatalf("DropStagingSchema: %v", err)
	}
	if schemaExists(t, p, "staging_test_drop_one") {
		t.Fatal("staging schema of the removed region still exists")
	}
	if !schemaExists(t, p, "staging_test_drop_two") {
		t.Fatal("staging schema of another region was dropped")
	}
	if err := p.DropStagingSchema(ctx, "test-drop-one"); err != nil {
		t.Fatalf("dropping a missing schema: %v", err)
	}

	dropped, err := p.DropStagingSchemas(ctx)
	if err != nil {
		t.Fatalf("DropStagingSchemas: %v", err)
	}
	if !slices.Contains(dropped, "staging_test_drop_two") || schemaExists(t, p, "staging_test_drop_two") {
		t.Fatalf("dropped = %v", dropped)
	}
	if !schemaExists(t, p, "public") {
		t.Fatal("public schema gone")
	}
}
