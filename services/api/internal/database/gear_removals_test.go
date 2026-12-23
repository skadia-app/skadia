package database

import (
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Merging two items keeps what the user removed, except where the activity
// has the remaining item.
func TestMergeGearKeepsRemovals(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	var gearIDs, activityIDs []string
	for _, name := range []string{"Kept shoes", "Merged shoes"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "shoes"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs = append(gearIDs, item.ID)
	}
	for range 2 {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at) VALUES ($1,'running',now()) RETURNING id`, user).Scan(&id); err != nil {
			t.Fatal(err)
		}
		activityIDs = append(activityIDs, id)
		added, err := db.AddActivityGearAssignment(ctx, user, id, gearIDs[1], "")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.RemoveActivityGearAssignment(ctx, user, id, added.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AddActivityGearAssignment(ctx, user, activityIDs[1], gearIDs[0], ""); err != nil {
		t.Fatal(err)
	}
	other := addRuleAssignedRemoval(t, db, user)
	if err := mergeGearNow(ctx, db, user, gearIDs[0], gearIDs[1]); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_gear_removals WHERE activity_id=$1)`, other).Scan(&kept); err != nil || !kept {
		t.Errorf("entry of an unrelated activity kept=%v: %v", kept, err)
	}
	var activity, item string
	if err := db.Pool.QueryRow(ctx, `SELECT min(activity_id::text),min(gear_id::text) FROM activity_gear_removals
		WHERE activity_id=ANY($1::uuid[]) HAVING count(*)=1`, activityIDs).Scan(&activity, &item); err != nil {
		t.Fatal(err)
	}
	if activity != activityIDs[0] || item != gearIDs[0] {
		t.Errorf("removal of %s on %s, want %s on %s", item, activity, gearIDs[0], activityIDs[0])
	}
}

// addRuleAssignedRemoval creates an activity whose removed item a rule has
// assigned again. The entry stays, as it was the user's choice.
func addRuleAssignedRemoval(t *testing.T, db *DB, user string) (activityID string) {
	t.Helper()
	item, err := db.CreateGear(t.Context(), user, &model.GearCreate{Name: "Rule shoes", Type: "shoes"})
	if err != nil {
		t.Fatal(err)
	}
	activityID = insertGearAssignmentTestActivity(t, db, user, "Rule run")
	if _, err := db.Pool.Exec(t.Context(), `WITH assigned AS (
		INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'primary','rule'))
		INSERT INTO activity_gear_removals(activity_id,gear_id) VALUES ($2,$3)`, user, activityID, item.ID); err != nil {
		t.Fatal(err)
	}
	return activityID
}

// The cleanup after a merge covers only what was merged; a restore covers all
// of the user's activities. Entries of rule-assigned gear stay either way.
func TestDropAssignedGearRemovalsScope(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	addRuleAssignedRemoval(t, db, user)
	item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Shoes", Type: "shoes"})
	if err != nil {
		t.Fatal(err)
	}
	var activityIDs []string
	for range 3 {
		id := insertGearAssignmentTestActivity(t, db, user, "Run")
		if _, err := db.Pool.Exec(ctx, `WITH assigned AS (
			INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'primary','import'))
			INSERT INTO activity_gear_removals(activity_id,gear_id) VALUES ($2,$3)`, user, id, item.ID); err != nil {
			t.Fatal(err)
		}
		activityIDs = append(activityIDs, id)
	}
	for _, step := range []struct {
		activityID, gearID string
		want               int
	}{
		{activityIDs[0], "", 3},
		{activityIDs[1], item.ID, 2},
		{"", "", 1},
	} {
		if err := DropAssignedGearRemovalsTx(ctx, db.Pool, user, step.activityID, step.gearID); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_removals r JOIN activities a ON a.id=r.activity_id WHERE a.user_id=$1`, user).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != step.want {
			t.Errorf("after activity %q, gear %q: %d entries left, want %d", step.activityID, step.gearID, left, step.want)
		}
	}
}

// An item that stays on the activity in another role was not removed.
func TestRemovingOneRoleKeepsGearImportable(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Two roles", Type: "shoes"})
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at) VALUES ($1,'running',now()) RETURNING id`, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for i, role := range []string{"worn", "carried"} {
		if _, err := db.AddActivityGearAssignment(ctx, user, id, item.ID, role); err != nil {
			t.Fatal(i, err)
		}
	}
	for want := range 2 {
		rows, err := db.ListActivityGearAssignments(ctx, user, id)
		if err != nil || len(rows) == 0 {
			t.Fatal(rows, err)
		}
		if err := db.RemoveActivityGearAssignment(ctx, user, id, rows[0].ID); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_removals WHERE activity_id=$1`, id).Scan(&count); err != nil || count != want {
			t.Fatalf("removals=%d, want %d: %v", count, want, err)
		}
	}
}

// Each activity remembers the item it had, also in a bulk change.
func TestBulkPrimaryGearRemembersReplacedItems(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	gearIDs := map[string]string{}
	for _, name := range []string{"A", "B", "Target"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs[name] = item.ID
	}
	want := map[string]string{}
	var activityIDs []string
	for _, name := range []string{"B", "A", "B", "Target"} {
		id := insertGearAssignmentTestActivity(t, db, user, name)
		if _, err := db.AddActivityGearAssignment(ctx, user, id, gearIDs[name], ""); err != nil {
			t.Fatal(err)
		}
		activityIDs = append(activityIDs, id)
		if name != "Target" {
			want[id] = gearIDs[name]
		}
	}
	if _, err := SetUserPrimaryGearTx(ctx, db.Pool, user, gearIDs["Target"], activityIDs); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Pool.Query(ctx, `SELECT activity_id::text,gear_id::text FROM activity_gear_removals WHERE activity_id=ANY($1::uuid[])`, activityIDs)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var activity, item string
	if _, err := pgx.ForEachRow(rows, []any{&activity, &item}, func() error { got[activity] = item; return nil }); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("removals %v, want %v", got, want)
	}
}
