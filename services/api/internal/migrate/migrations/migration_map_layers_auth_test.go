package migrations_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_MapLayersAuth_ConstraintsAndRoundTrip checks that a key is stored
// only with its servers and for maps the server loads, and that the migration can
// be undone and applied again.
func TestMigration_MapLayersAuth_ConstraintsAndRoundTrip(t *testing.T) {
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
	down, up := readMigrationSQL(t, "*_map_layers_auth.down.sql"), readMigrationSQL(t, "*_map_layers_auth.up.sql")
	tables := []string{"map_layers", "user_map_layers"}

	exec(down)
	exec(down)
	for _, table := range tables {
		for _, column := range []string{"auth_header", "auth_secret_enc", "auth_secret_origins"} {
			if columnExists(t, tx, table, column) {
				t.Errorf("down keeps %s.%s", table, column)
			}
		}
	}
	exec(`
		INSERT INTO map_layers (key, role, name, source_kind, url_template, proxy_through_backend)
		VALUES ('synthetic-auth', 'base', 'Synthetic auth', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', true)`)
	exec(`
		WITH u AS (
			INSERT INTO users (username, email, registration_source)
			SELECT name, name || '@example.com', 'test' FROM (SELECT 'map-auth-' || gen_random_uuid()::text AS name) n
			RETURNING id
		)
		INSERT INTO user_map_layers (user_id, name, source_kind, url_template, proxy_through_backend)
		SELECT id, 'Synthetic auth', 'raster_tiles', 'https://tiles.example.com/{z}/{x}/{y}.png', true FROM u`)
	exec(up)
	exec(up)

	for _, table := range tables {
		for change, allowed := range map[string]bool{
			`auth_header = 'X-Api-Key'`:     true,
			`auth_header = ''`:              false,
			`auth_header = repeat('a', 65)`: false,
			`auth_secret_enc = 'x', auth_secret_origins = '{https://tiles.example.com:443}'`: true,
			`auth_secret_enc = 'x'`:                                    false,
			`auth_secret_origins = '{https://tiles.example.com:443}'`:  false,
			`proxy_through_backend = false`:                            true,
			`proxy_through_backend = false, auth_header = 'X-Api-Key'`: false,
			`proxy_through_backend = false, auth_secret_enc = 'x', auth_secret_origins = '{https://tiles.example.com:443}'`: false,
		} {
			sub, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			tag, err := sub.Exec(ctx, `UPDATE `+table+` SET `+change+` WHERE name = 'Synthetic auth'`)
			if (err == nil) != allowed || err == nil && tag.RowsAffected() != 1 {
				t.Errorf("%s: %s: %v", table, change, err)
			}
			if err := sub.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
				t.Fatal(err)
			}
		}
	}
}
