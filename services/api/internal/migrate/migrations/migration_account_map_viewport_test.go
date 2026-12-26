package migrations_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_AccountMapViewport_Reversible(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	id := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,registration_source) VALUES ($1,$2,'test')`, id, "map_view_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	var empty bool
	if err := tx.QueryRow(ctx, `SELECT map_viewport IS NULL FROM users WHERE id=$1`, id).Scan(&empty); err != nil || !empty {
		t.Fatal("new user has an implicit viewport")
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET map_viewport='{"center":[0,0],"zoom":0,"viewMode":"off","baseStyle":"osm"}' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	for _, direction := range []string{"down", "up"} {
		paths, err := filepath.Glob("*_account_map_viewport." + direction + ".sql")
		if err != nil || len(paths) != 1 {
			t.Fatal("viewport migration missing or ambiguous")
		}
		sql, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("migration %s: %v", direction, err)
		}
	}
	if err := tx.QueryRow(ctx, `SELECT map_viewport IS NULL FROM users WHERE id=$1`, id).Scan(&empty); err != nil || !empty {
		t.Fatal("rollback/reapply did not retain the user with an unset preference")
	}
}
