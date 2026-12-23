package database

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGearMergeSelectsSourceRemovalActivities(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	var gearIDs []string
	for _, name := range []string{"Target", "Source"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs = append(gearIDs, item.ID)
	}
	assigned := insertGearAssignmentTestActivity(t, db, user, "Source assignment")
	removed := insertGearAssignmentTestActivity(t, db, user, "Source removal without assignment")
	targetOnly := insertGearAssignmentTestActivity(t, db, user, "Unrelated target assignment")
	for _, pair := range []struct{ activity, gear string }{{assigned, gearIDs[1]}, {removed, gearIDs[1]}, {targetOnly, gearIDs[0]}} {
		entry, err := db.AddActivityGearAssignment(ctx, user, pair.activity, pair.gear, "")
		if err != nil {
			t.Fatal(err)
		}
		if pair.activity == removed {
			if err := db.RemoveActivityGearAssignment(ctx, user, pair.activity, entry.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := []string{assigned, removed}
	slices.Sort(want)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	got, err := queryGearMergeActivities(ctx, tx, gearMergeActivitiesSQL, user, gearIDs[1])
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("source activities=%v err=%v, want %v", got, err, want)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := mergeGearNow(ctx, db, user, gearIDs[0], gearIDs[1]); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_gear_removals WHERE activity_id=$1 AND gear_id=$2)`, removed, gearIDs[0]).Scan(&kept); err != nil || !kept {
		t.Fatalf("source removal transferred=%v err=%v", kept, err)
	}
}

func TestGearMergeLeavesUnrelatedTargetRemovalUntouched(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	var gearIDs []string
	for _, name := range []string{"Target", "Source"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs = append(gearIDs, item.ID)
	}
	targetOnly := insertGearAssignmentTestActivity(t, db, user, "Target-only prior import")
	// The same normal stored combination used by the scoped cleanup tests.
	if _, err := db.Pool.Exec(ctx, `WITH assigned AS (
		INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
		VALUES ($1,$2,$3,'primary','import'))
		INSERT INTO activity_gear_removals(activity_id,gear_id) VALUES ($2,$3)`, user, targetOnly, gearIDs[0]); err != nil {
		t.Fatal(err)
	}
	if err := mergeGearNow(ctx, db, user, gearIDs[0], gearIDs[1]); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM activity_gear_removals WHERE activity_id=$1 AND gear_id=$2)`, targetOnly, gearIDs[0]).Scan(&kept); err != nil || !kept {
		t.Fatalf("unrelated target-only removal kept=%v err=%v", kept, err)
	}
}

// Merging two items carries the open proposals over to the one that stays, and
// drops those that the merge answers.
func TestGearMergeMovesProposals(t *testing.T) {
	for name, switched := range map[string]bool{"before the switch": false, "after the switch": true} {
		t.Run(name, func(t *testing.T) {
			db, user := gearTestDB(t)
			ctx := t.Context()
			x := workshopMergeTest{t, db, user}
			kept, merged := gearMergeCreateGear(t, db, user, "Kept"), gearMergeCreateGear(t, db, user, "Merged")
			if switched {
				x.commit(WorkshopChange{Kind: "takeover", At: time.Now().UTC().Add(-time.Hour), Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
			}
			for _, a := range []struct {
				title             string
				merged, kept      string // role of the proposal, "" for none
				assigned, removed string
			}{
				{title: "1 moves", merged: "primary"},
				{title: "2 proposed twice", merged: "primary", kept: "additional"},
				{title: "3 has the kept item", merged: "additional", assigned: kept},
				{title: "4 lost the kept item", merged: "primary", removed: kept},
				{title: "5 has the merged item", kept: "primary", assigned: merged},
				{title: "6 lost the merged item", kept: "primary", removed: merged},
				{title: "7 not affected", kept: "additional"},
			} {
				activity := insertGearAssignmentTestActivity(t, db, user, a.title)
				for gear, role := range map[string]string{merged: a.merged, kept: a.kept} {
					if role != "" {
						x.run(`INSERT INTO workshop_assignment_reviews(user_id,activity_id,gear_id,started_at,source,role_key) SELECT $1,$2,$3,started_at,'import',$4 FROM activities WHERE id=$2`, user, activity, gear, role)
					}
				}
				if a.assigned != "" {
					x.run(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'additional','import')`, user, activity, a.assigned)
				}
				if a.removed != "" {
					x.run(`INSERT INTO activity_gear_removals(activity_id,gear_id) VALUES($1,$2)`, activity, a.removed)
				}
			}
			preview, err := db.PreviewGearMerge(ctx, user, kept, merged)
			if err != nil || len(preview.Conflicts) != 0 {
				t.Fatalf("preview conflicts %v, %v", preview.Conflicts, err)
			}
			if _, err := db.MergeGear(ctx, user, kept, merged, preview.Digest); err != nil {
				t.Fatal(err)
			}
			var open []string
			var others int
			if err := db.Pool.QueryRow(ctx, `SELECT ARRAY(SELECT a.title||': '||r.role_key FROM workshop_assignment_reviews r JOIN activities a ON a.id=r.activity_id WHERE r.gear_id=$2 ORDER BY 1),
 (SELECT count(*) FROM workshop_assignment_reviews WHERE user_id=$1 AND gear_id<>$2)`, user, kept).Scan(&open, &others); err != nil {
				t.Fatal(err)
			}
			if want := []string{"1 moves: primary", "2 proposed twice: primary", "7 not affected: additional"}; !slices.Equal(open, want) || others != 0 {
				t.Errorf("proposals %v, %d of the merged item, want %v", open, others, want)
			}
		})
	}
}
