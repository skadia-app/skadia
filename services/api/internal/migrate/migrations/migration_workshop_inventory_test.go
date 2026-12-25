package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// clearInventoryInUse removes, inside the caller's transaction, the rows the
// inventory down migration refuses to drop (stored components without gear,
// taken-over accounts). The test database is shared with other packages, so
// the tests cannot rely on those tables being empty; the caller rolls back.
// Run it after the later workshop down migrations, whose triggers would
// otherwise react to the changes.
func clearInventoryInUse(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM gear_components WHERE gear_id IS NULL`,
		`UPDATE workshop_accounts SET taken_over_at = NULL WHERE taken_over_at IS NOT NULL`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("clear inventory rows: %v", err)
		}
	}
}

func TestMigration_WorkshopInventory_OwnershipAndNumbers(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	user, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{user, other} {
		if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, id, "stock_"+id[:8], id+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	var gear, parent, owner, child string
	var number int64
	if err := tx.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Touring','bike','bike') RETURNING id`, user).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','other') RETURNING id,user_id,part_number`, gear).Scan(&parent, &owner, &number); err != nil {
		t.Fatal(err)
	}
	if owner != user || number != 1 {
		t.Fatalf("legacy insert assigned %s #%d", owner, number)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO gear_components(user_id,name,type,status) VALUES($1,'Wheel','other','stored') RETURNING id,part_number`, user).Scan(&child, &number); err != nil {
		t.Fatal(err)
	}
	if number != 2 {
		t.Fatalf("stock number %d", number)
	}
	for _, test := range []struct {
		q    string
		args []any
	}{
		{`UPDATE gear_components SET user_id=$1 WHERE id=$2`, []any{other, child}},
		{`UPDATE gear_components SET part_number=12 WHERE id=$1`, []any{child}},
		{`INSERT INTO gear_components(user_id,gear_id,name,type) VALUES($1,$2,'Wheel','other')`, []any{other, gear}},
		{`INSERT INTO gear_components(user_id,parent_component_id,name,type) VALUES($1,$2,'Wheel','other')`, []any{other, parent}},
	} {
		sub, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sub.Exec(ctx, test.q, test.args...); err == nil {
			t.Errorf("accepted invalid operation %s", test.q)
		}
		if err := sub.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gear WHERE id=$1`, gear); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM gear_components WHERE user_id=$1 AND gear_id IS NULL AND status='stored'`, user).Scan(&count); err != nil || count != 2 {
		t.Fatalf("stored count %d: %v", count, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id=$1`, user); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM gear_components WHERE user_id=$1)+(SELECT count(*) FROM workshop_accounts WHERE user_id=$1)`, user).Scan(&count); err != nil || count != 0 {
		t.Fatalf("after account deletion %d: %v", count, err)
	}
}

func TestMigration_WorkshopInventory_Backfill(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// The data area policy of the parts names the owner the inventory adds.
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_sql_agent_data_areas.down.sql")); err != nil {
		t.Fatal(err)
	}
	// Pairs kept apart reference the owner key the inventory adds.
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_gear_distinct_pairs.down.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_guard.down.sql")); err != nil {
		t.Fatal(err)
	}
	// Reviewed assignments reference the owner key the inventory adds.
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_assignment_reviews.down.sql")); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_revisions.down.sql")); err != nil {
		t.Fatal(err)
	}
	clearInventoryInUse(t, ctx, tx)
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_inventory.down.sql")); err != nil {
		t.Fatal(err)
	}
	user := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`, user, "stock_"+user[:8], user+"@example.com"); err != nil {
		t.Fatal(err)
	}
	var gear, parent string
	if err := tx.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Touring','bike','bike') RETURNING id`, user).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','wheel') RETURNING id`, gear).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type,parent_component_id) VALUES($1,'Tyre','tire',$2)`, gear, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_inventory.up.sql")); err != nil {
		t.Fatal(err)
	}
	var number int64
	if err := tx.QueryRow(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','wheel') RETURNING part_number`, gear).Scan(&number); err != nil || number != 3 {
		t.Fatalf("next number %d: %v", number, err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM gear_components WHERE user_id=$1 AND parent_component_id=$2`, user, parent).Scan(&count); err != nil || count != 1 {
		t.Fatalf("child count %d: %v", count, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE workshop_accounts SET taken_over_at=now() WHERE user_id=$1`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_inventory.down.sql")); err == nil {
		t.Fatal("lossy rollback accepted")
	}
}
