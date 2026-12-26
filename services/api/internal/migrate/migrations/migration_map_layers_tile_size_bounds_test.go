package migrations_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_MapLayersTileSizeBounds_ConstraintsAndRoundTrip checks the
// defaults of existing layers, the rules of the new columns and that the
// migration can be undone and applied again.
func TestMigration_MapLayersTileSizeBounds_ConstraintsAndRoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	down, up := readMigrationSQL(t, "*_map_layers_tile_size_bounds.down.sql"), readMigrationSQL(t, "*_map_layers_tile_size_bounds.up.sql")
	tables := []string{"map_layers", "user_map_layers"}

	exec(down)
	exec(down)
	for _, table := range tables {
		for _, column := range []string{"tile_size", "bounds_west", "bounds_south", "bounds_east", "bounds_north"} {
			if columnExists(t, tx, table, column) {
				t.Errorf("%s.%s still exists after down", table, column)
			}
		}
	}
	exec(`
		WITH u AS (
			INSERT INTO users (username, email, registration_source)
			SELECT name, name || '@example.com', 'test' FROM (SELECT 'tile-size-' || gen_random_uuid()::text AS name) n
			RETURNING id
		)
		INSERT INTO user_map_layers (user_id, name, url_template)
		SELECT id, 'Synthetic', 'https://tiles.example.com/{z}/{x}/{y}.png' FROM u`)
	exec(up)
	exec(up)

	for _, table := range tables {
		var rows, defaults int
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			SELECT count(*), count(*) FILTER (WHERE tile_size = 256
				AND num_nonnulls(bounds_west, bounds_south, bounds_east, bounds_north) = 0)
			FROM %s`, table)).Scan(&rows, &defaults); err != nil {
			t.Fatal(err)
		}
		if rows == 0 || rows != defaults {
			t.Errorf("%s: %d of %d layers have the defaults", table, defaults, rows)
		}
		for set, allowed := range map[string]bool{
			"512, NULL, NULL, NULL, NULL":          true,
			"256, 10, 47, 12, 48":                  true,
			"256, -180, -85.0511, 180, 85.0511":    true,
			"1024, NULL, NULL, NULL, NULL":         false,
			"NULL, NULL, NULL, NULL, NULL":         false,
			"256, NULL, 47, 12, 48":                false,
			"256, 10, NULL, 12, 48":                false,
			"256, 10, 47, NULL, 48":                false,
			"256, 10, 47, 12, NULL":                false,
			"256, 12, 47, 12, 48":                  false,
			"256, 10, 48, 12, 47":                  false,
			"256, 170, 47, 190, 48":                false,
			"256, -181, 47, 12, 48":                false,
			"256, 10, -86, 12, 48":                 false,
			"256, 10, 47, 12, 86":                  false,
			"256, 10, 47, 'NaN', 48":               false,
			"256, '-Infinity', 47, 12, 'Infinity'": false,
		} {
			err := pgx.BeginFunc(ctx, tx, func(sub pgx.Tx) error {
				_, err := sub.Exec(ctx, fmt.Sprintf(
					`UPDATE %s SET (tile_size, bounds_west, bounds_south, bounds_east, bounds_north) = (%s)`, table, set))
				return err
			})
			if err == nil != allowed {
				t.Errorf("%s (%s): %v", table, set, err)
			}
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); err != nil && (!ok || pgErr.Code != "23514" && pgErr.Code != "23502") {
				t.Errorf("%s (%s): unexpected error %v", table, set, err)
			}
		}
	}
}
