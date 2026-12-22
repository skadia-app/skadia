package database

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMergeGearRequiresTwoItemsOfTheAccount(t *testing.T) {
	db, user := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()
	create := func(owner, name string) string {
		t.Helper()
		item, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE gear SET notes=$2 WHERE id=$1`, item.ID, name); err != nil {
			t.Fatal(err)
		}
		id := insertGearAssignmentTestActivity(t, db, owner, name)
		if _, err := db.AddActivityGearAssignment(ctx, owner, id, item.ID, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES ($1,$2,'chain')`, item.ID, name); err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	own, second, outside := create(user, "own"), create(user, "second"), create(other, "outside")
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET notes=NULL WHERE id=$1`, own); err != nil {
		t.Fatal(err)
	}
	state := func() (s string) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_array(g.name,g.notes,g.brand,
			ARRAY(SELECT name FROM gear_components WHERE gear_id=g.id ORDER BY name),
			(SELECT count(*) FROM activity_gear_assignments WHERE gear_id=g.id)) ORDER BY g.name)::text
			FROM gear g WHERE id=ANY($1::uuid[])`, []string{own, second, outside}).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	for _, tc := range []struct{ name, target, source string }{
		{"source not in account", own, outside},
		{"target not in account", outside, own},
		{"unknown source", own, uuid.NewString()},
		{"same item", second, second},
		{"same item in upper case", second, strings.ToUpper(second)},
	} {
		if err := db.MergeGear(ctx, user, tc.target, tc.source); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", tc.name, err)
		}
		if after := state(); after != before {
			t.Errorf("%s changed gear: %s, want %s", tc.name, after, before)
			before = after
		}
	}
	if err := db.MergeGear(ctx, user, own, second); err != nil {
		t.Fatal(err)
	}
	var notes string
	var persistedAssignments, usageActivities, components int
	var movingTime int64
	var sourceExists bool
	if err := db.Pool.QueryRow(ctx, `SELECT g.notes, g.total_activities, g.total_moving_time_s,
			(SELECT count(*) FROM activity_gear_assignments WHERE gear_id=g.id),
			(SELECT count(*) FROM gear_components WHERE gear_id=g.id),
			EXISTS(SELECT FROM gear WHERE id=$2)
		FROM gear g WHERE id=$1`, own, second).Scan(&notes, &usageActivities, &movingTime, &persistedAssignments, &components, &sourceExists); err != nil {
		t.Fatal(err)
	}
	if notes != "second" || persistedAssignments != 2 || usageActivities != 2 || movingTime != 1200 || components != 2 || sourceExists {
		t.Errorf("merge: notes=%q, assignments=%d, usage activities=%d, moving time=%d, components=%d, source exists=%t",
			notes, persistedAssignments, usageActivities, movingTime, components, sourceExists)
	}
}

func TestValidateGearMergeActivities(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	var gearIDs []string
	for _, name := range []string{"Target", "Source", "Other"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gearIDs = append(gearIDs, item.ID)
	}
	first := insertGearAssignmentTestActivity(t, db, user, "First merge activity")
	second := insertGearAssignmentTestActivity(t, db, user, "Second merge activity")
	targetOnly := insertGearAssignmentTestActivity(t, db, user, "Target-only merge activity")
	other := insertGearAssignmentTestActivity(t, db, user, "Unrelated merge activity")
	for _, assignment := range []struct{ activity, gear, role string }{
		{first, gearIDs[0], "primary"},
		{first, gearIDs[1], "additional"},
		{second, gearIDs[1], "primary"},
		{second, gearIDs[1], "additional"},
		{targetOnly, gearIDs[0], "primary"},
		{other, gearIDs[2], "primary"},
	} {
		if _, err := db.AddActivityGearAssignment(ctx, user, assignment.activity, assignment.gear, assignment.role); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{first, second}
	slices.Sort(want)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids, err := gearMergeActivityIDs(ctx, tx, user, gearIDs[1])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("activity IDs = %v, want distinct sorted source activities %v", ids, want)
	}
	_, pending, err := lockActivitiesForGearChange(ctx, tx, user, ids)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockGear(ctx, tx, user, gearIDs[:2], pending...); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		locked  []string
		changed bool
	}{
		{"unchanged", want, false},
		{"new activity", want[:1], true},
		{"first assignment", nil, true},
		{"removed activity", append(slices.Clone(want), other), true},
		{"replaced activity", []string{first, other}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locked := slices.Clone(tc.locked)
			slices.Sort(locked)
			err := validateGearMergeActivities(ctx, tx, user, gearIDs[1], locked)
			if tc.changed && !errors.Is(err, ErrGearMergeActivitiesChanged) {
				t.Fatalf("error = %v, want ErrGearMergeActivitiesChanged", err)
			}
			if !tc.changed && err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := validateGearMergeActivities(ctx, tx, user, uuid.NewString(), nil); err != nil {
		t.Fatalf("empty unchanged selection: %v", err)
	}
}
