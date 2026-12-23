package migrations_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_GearComponentParentUnlink(t *testing.T) {
	read := func(suffix string) string {
		t.Helper()
		paths, err := filepath.Glob("*_gear_component_parent_unlink." + suffix + ".sql")
		if err != nil || len(paths) != 1 {
			t.Fatalf("migration files = %v, err %v", paths, err)
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // test rollback
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	addUserGear := func() (userID, gearID string) {
		t.Helper()
		userID, gearID = uuid.NewString(), uuid.NewString()
		exec(`INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`, userID, "parent_"+userID[:8], userID[:8]+"@example.com")
		exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Example', 'bike', 'bike')`, gearID, userID)
		return userID, gearID
	}
	addComponent := func(gearID string, parentID *string) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO gear_components (id, gear_id, parent_component_id, name, type) VALUES ($1, $2, $3, 'Part', 'other')`, id, gearID, parentID)
		return id
	}
	parentOf := func(id string) *string {
		t.Helper()
		var parent *string
		if err := tx.QueryRow(ctx, `SELECT parent_component_id::text FROM gear_components WHERE id = $1`, id).Scan(&parent); err != nil {
			t.Fatal(err)
		}
		return parent
	}

	exec(read("down"))
	userID, gearID := addUserGear()
	secondGearID := uuid.NewString()
	exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Second', 'bike', 'bike')`, secondGearID, userID)
	_, otherGearID := addUserGear()
	parent, otherParent := addComponent(secondGearID, nil), addComponent(otherGearID, nil)
	kept, cleared := addComponent(gearID, &parent), addComponent(gearID, &otherParent)
	own := addComponent(gearID, nil)
	exec(`UPDATE gear_components SET parent_component_id = id WHERE id = $1`, own)

	exec(read("up"))
	if got := parentOf(kept); got == nil || *got != parent {
		t.Errorf("parent within the account = %v, want %s", got, parent)
	}
	if got := parentOf(cleared); got != nil {
		t.Errorf("parent outside the account = %s, want none", *got)
	}
	if got := parentOf(own); got != nil {
		t.Errorf("component is still its own parent")
	}
	// Later schemas keep the components of deleted gear, so delete the parent itself.
	exec(`DELETE FROM gear_components WHERE id = $1`, parent)
	if got := parentOf(kept); got != nil {
		t.Errorf("parent after deleting it = %s, want none", *got)
	}
}
