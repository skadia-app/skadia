package migrations_test

import (
	"context"
	"strings"
	"testing"
)

// The online place search setting is off by default, and the place name
// trigram index exists on a database without map data, in the form
// requiredIndexes lists it.
func TestMigration_GeosearchOnline(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	var def string
	var notNull bool
	if err := pool.QueryRow(ctx, `
		SELECT column_default, is_nullable = 'NO'
		FROM information_schema.columns
		WHERE table_name = 'user_enrichment_settings' AND column_name = 'geosearch_online_enabled'`,
	).Scan(&def, &notNull); err != nil {
		t.Fatalf("geosearch_online_enabled column: %v", err)
	}
	if def != "false" || !notNull {
		t.Fatalf("geosearch_online_enabled default %q not null %v, want false and not null", def, notNull)
	}

	var indexDef string
	if err := pool.QueryRow(ctx, `SELECT pg_get_indexdef('idx_osm_pois_place_name_trgm'::regclass)`).Scan(&indexDef); err != nil {
		t.Fatalf("idx_osm_pois_place_name_trgm: %v", err)
	}
	want := `USING gin (name gin_trgm_ops) WHERE ((name IS NOT NULL) AND (category = ANY (ARRAY['settlement'::text, 'summit'::text, 'pass'::text])))`
	if !strings.HasSuffix(indexDef, want) {
		t.Fatalf("index definition %q, want suffix %q", indexDef, want)
	}
}
