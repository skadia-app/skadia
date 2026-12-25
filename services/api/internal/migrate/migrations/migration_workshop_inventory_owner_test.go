package migrations_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_WorkshopInventory_CrossOwnerParent(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Downgrade the later migrations that exist, newest first, then
	// the inventory itself.
	for _, pattern := range []string{"*_sql_agent_data_areas.down.sql", "*_gear_distinct_pairs.down.sql", "*_workshop_guard.down.sql", "*_workshop_assignment_reviews.down.sql", "*_workshop_revisions.down.sql", "*_workshop_inventory.down.sql"} {
		if matches, _ := filepath.Glob(pattern); len(matches) == 0 && !strings.Contains(pattern, "inventory") {
			continue
		}
		if strings.Contains(pattern, "inventory") {
			clearInventoryInUse(t, ctx, tx)
		}
		if _, err := tx.Exec(ctx, readMigrationSQL(t, pattern)); err != nil {
			t.Fatal(err)
		}
	}
	var gears, parts [2]string
	for i := range gears {
		user := uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, user, "cross_"+user[:8], user+"@example.com"); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Touring','bike','bike') RETURNING id`, user).Scan(&gears[i]); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','wheel') RETURNING id`, gears[i]).Scan(&parts[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,parent_component_id) VALUES($1,'Tyre','tire',$2)`, gears[0], parts[1]); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, readMigrationSQL(t, "*_workshop_inventory.up.sql"))
	if err == nil || !strings.Contains(err.Error(), "1 component(s) reference a parent component of another account") {
		t.Fatalf("cross-owner parent: %v", err)
	}
}
