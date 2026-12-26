package migrations_test

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_ReverseGeocodeCacheEndpoint_RoundTrip checks that stored
// answers, whose service is unknown, are removed, that the same place can be
// stored per service and that the migration can be undone and applied again.
func TestMigration_ReverseGeocodeCacheEndpoint_RoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	rows := func() (n int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM reverse_geocode_cache`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	down, up := readMigrationSQL(t, "*_reverse_geocode_cache_endpoint.down.sql"), readMigrationSQL(t, "*_reverse_geocode_cache_endpoint.up.sql")

	exec(down)
	exec(down)
	if columnExists(t, tx, "reverse_geocode_cache", "endpoint") {
		t.Error("endpoint still exists after down")
	}
	exec(`INSERT INTO reverse_geocode_cache (lat_key, lng_key, provider, city) VALUES (12345, 67891, 'photon', 'Synthetic')`)
	exec(up)
	exec(up)
	if n := rows(); n != 0 {
		t.Errorf("%d answers of an unknown service are left", n)
	}
	exec(`INSERT INTO reverse_geocode_cache (lat_key, lng_key, provider, endpoint, city) VALUES
		(12345, 67891, 'photon', '', 'Synthetic'), (12345, 67891, 'photon', 'abc', 'Synthetic')`)
	exec(down)
	if n := rows(); n != 0 {
		t.Errorf("%d answers are left after down", n)
	}
	exec(up)
}
