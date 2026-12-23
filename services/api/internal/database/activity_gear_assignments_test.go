package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestListActivityGearAssignmentsReturnsAllRoles(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Primary Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike: %v", err)
	}
	helmet, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Trail Helmet", Type: "helmet"})
	if err != nil {
		t.Fatalf("CreateGear helmet: %v", err)
	}

	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'gear-assignment-act', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-aga-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})

	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'test'), ($1, $2, $4, 'worn', 'test')`,
		userID, activityID, bike.ID, helmet.ID,
	); err != nil {
		t.Fatalf("insert assignments: %v", err)
	}

	assignments, err := db.ListActivityGearAssignments(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	if len(assignments) != 2 {
		t.Fatalf("assignments len = %d, want 2: %#v", len(assignments), assignments)
	}
	if assignments[0].GearID != bike.ID || assignments[0].RoleKey != "primary" || assignments[0].RoleLabel != "Hauptausrüstung" {
		t.Fatalf("first assignment = %#v, want primary bike", assignments[0])
	}
	if assignments[1].GearID != helmet.ID || assignments[1].RoleKey != "worn" || assignments[1].RoleLabel != "Getragen" {
		t.Fatalf("second assignment = %#v, want worn helmet", assignments[1])
	}
}

func TestAddAndRemoveActivityGearAssignmentUsesGearDefaultRole(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	helmet, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Default Helmet", Type: "helmet"})
	if err != nil {
		t.Fatalf("CreateGear helmet: %v", err)
	}

	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'gear-add-act', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-add-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})

	assignment, err := db.AddActivityGearAssignment(ctx, userID, activityID, helmet.ID, "")
	if err != nil {
		t.Fatalf("AddActivityGearAssignment: %v", err)
	}
	if assignment.RoleKey != "worn" || assignment.RoleLabel != "Getragen" {
		t.Fatalf("assignment role = %s/%s, want worn/Getragen", assignment.RoleKey, assignment.RoleLabel)
	}

	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, assignment.ID); err != nil {
		t.Fatalf("RemoveActivityGearAssignment: %v", err)
	}
	assignments, err := db.ListActivityGearAssignments(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments after remove: %v", err)
	}
	if len(assignments) != 0 {
		t.Fatalf("assignments after remove = %#v, want none", assignments)
	}
}

func TestAddActivityGearAssignmentKeepsExistingPrimary(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	firstBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "First Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear first bike: %v", err)
	}
	secondBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Second Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear second bike: %v", err)
	}

	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'gear-keep-primary-act', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-kp-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})

	first, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	if first.RoleKey != "primary" {
		t.Fatalf("first bike role = %q, want primary", first.RoleKey)
	}

	// Adding the same primary gear again is a no-op on the existing row.
	again, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike again: %v", err)
	}
	if again.ID != first.ID || again.RoleKey != "primary" {
		t.Fatalf("re-adding primary = %#v, want existing primary %s", again, first.ID)
	}

	second, err := db.AddActivityGearAssignment(ctx, userID, activityID, secondBike.ID, "")
	if err != nil {
		t.Fatalf("add second bike: %v", err)
	}
	if second.RoleKey != "additional" {
		t.Fatalf("second bike role = %q, want additional while a primary exists", second.RoleKey)
	}

	secondAgain, err := db.AddActivityGearAssignment(ctx, userID, activityID, secondBike.ID, "")
	if err != nil {
		t.Fatalf("add second bike again: %v", err)
	}
	if secondAgain.ID != second.ID {
		t.Fatalf("re-adding second bike created %s, want existing %s", secondAgain.ID, second.ID)
	}

	assignments, err := db.ListActivityGearAssignments(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	if len(assignments) != 2 {
		t.Fatalf("assignments = %#v, want both bikes", assignments)
	}
	if assignments[0].GearID != firstBike.ID || assignments[0].RoleKey != "primary" {
		t.Fatalf("primary assignment = %#v, want first bike", assignments[0])
	}
	if assignments[1].GearID != secondBike.ID || assignments[1].RoleKey != "additional" {
		t.Fatalf("second assignment = %#v, want second bike as additional", assignments[1])
	}

	var firstActivities, secondActivities int
	if err := db.Pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, firstBike.ID).Scan(&firstActivities); err != nil {
		t.Fatalf("load first bike usage: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, secondBike.ID).Scan(&secondActivities); err != nil {
		t.Fatalf("load second bike usage: %v", err)
	}
	if firstActivities != 1 || secondActivities != 1 {
		t.Fatalf("usage first=%d second=%d, want 1 each", firstActivities, secondActivities)
	}
}

func TestAddActivityGearAssignmentExplicitPrimaryKeepsPreviousAsAdditional(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	firstBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Old Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear old bike: %v", err)
	}
	secondBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "New Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear new bike: %v", err)
	}
	ruleBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Rule Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear rule bike: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "explicit-primary")

	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, ""); err != nil {
		t.Fatalf("add old bike: %v", err)
	}
	// Explicit primary for gear that is not on the activity yet.
	primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, secondBike.ID, "primary")
	if err != nil {
		t.Fatalf("add new bike as primary: %v", err)
	}
	if primary.GearID != secondBike.ID || primary.RoleKey != "primary" {
		t.Fatalf("explicit primary = %#v, want new bike as primary", primary)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "additional", secondBike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{firstBike.ID: 1, secondBike.ID: 1})

	// Explicit primary for gear that is already "additional": its row is
	// promoted, no second row appears.
	back, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "primary")
	if err != nil {
		t.Fatalf("set old bike as primary again: %v", err)
	}
	if back.GearID != firstBike.ID || back.RoleKey != "primary" {
		t.Fatalf("explicit primary = %#v, want old bike as primary", back)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "primary", secondBike.ID: "additional"})

	var source string
	if err := db.Pool.QueryRow(ctx, `
		SELECT source FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`, activityID).Scan(&source); err != nil {
		t.Fatalf("load primary source: %v", err)
	}
	if source != "user" {
		t.Fatalf("primary source = %q, want user", source)
	}
	// Rules must not replace the user's choice.
	changed, _, err := SetPrimaryGearForActivityRespectingUserTx(ctx, db.Pool, activityID, userID, ruleBike.ID, "rule")
	if err != nil {
		t.Fatalf("rule assignment: %v", err)
	}
	if changed {
		t.Fatal("rule replaced the primary gear the user chose")
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "primary", secondBike.ID: "additional"})
}

func TestSetActivityPrimaryGearPromotesAnyRoleOnce(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	firstBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Kilo Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear first bike: %v", err)
	}
	carriedBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Juliet Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear carried bike: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "promote-carried")

	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, ""); err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	carried, err := db.AddActivityGearAssignment(ctx, userID, activityID, carriedBike.ID, "carried")
	if err != nil {
		t.Fatalf("add carried bike: %v", err)
	}

	// A carried bike set as primary: its own row is promoted, no second row.
	primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, carriedBike.ID, "primary")
	if err != nil {
		t.Fatalf("set carried bike as primary: %v", err)
	}
	if primary.ID != carried.ID || primary.RoleKey != "primary" {
		t.Fatalf("primary = %#v, want the carried row %s promoted", primary, carried.ID)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "additional", carriedBike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{firstBike.ID: 1, carriedBike.ID: 1})

	// A gear with two non-primary rows ends up with one primary row.
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "carried"); err != nil {
		t.Fatalf("add first bike as carried too: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "primary"); err != nil {
		t.Fatalf("set first bike as primary: %v", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "primary", carriedBike.ID: "additional"})
	assertGearActivities(t, db, map[string]int{firstBike.ID: 1, carriedBike.ID: 1})

	// Confirming the current primary also drops its other rows.
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "carried"); err != nil {
		t.Fatalf("add first bike as carried again: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "primary"); err != nil {
		t.Fatalf("confirm first bike as primary: %v", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "primary", carriedBike.ID: "additional"})
	assertGearActivities(t, db, map[string]int{firstBike.ID: 1, carriedBike.ID: 1})
}

func TestSetActivityPrimaryGearDemotesToTypeDefaultRole(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	shoes, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Golf Shoes", Type: "shoes.cycling"})
	if err != nil {
		t.Fatalf("CreateGear shoes: %v", err)
	}
	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Hotel Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "demote-default")

	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, shoes.ID, "primary"); err != nil {
		t.Fatalf("add shoes as primary: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "primary"); err != nil {
		t.Fatalf("set bike as primary: %v", err)
	}
	// Shoes default to "worn", so they are demoted to that role.
	assertGearRoles(t, db, userID, activityID, map[string]string{shoes.ID: "worn", bike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{shoes.ID: 1, bike.ID: 1})
}

func TestSetActivityPrimaryGearMergesPreviousPrimaryRows(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	shoes, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "India Shoes", Type: "shoes.cycling"})
	if err != nil {
		t.Fatalf("CreateGear shoes: %v", err)
	}
	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Juliet Two Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "demote-merge")

	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, shoes.ID, "primary"); err != nil {
		t.Fatalf("add shoes as primary: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, shoes.ID, "carried"); err != nil {
		t.Fatalf("add shoes as carried: %v", err)
	}
	// Two roles on one activity are still one use.
	assertGearActivities(t, db, map[string]int{shoes.ID: 1})

	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "primary"); err != nil {
		t.Fatalf("set bike as primary: %v", err)
	}
	// The shoes keep their carried row; the primary row is dropped, not
	// demoted to a second "worn" row.
	assertGearRoles(t, db, userID, activityID, map[string]string{shoes.ID: "carried", bike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{shoes.ID: 1, bike.ID: 1})
}

func assertGearRoles(t *testing.T, db *DB, userID, activityID string, want map[string]string) {
	t.Helper()
	assignments, err := db.ListActivityGearAssignments(context.Background(), userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	got := map[string]string{}
	for _, a := range assignments {
		if _, dup := got[a.GearID]; dup {
			t.Fatalf("gear %s has more than one assignment: %#v", a.GearID, assignments)
		}
		got[a.GearID] = a.RoleKey
	}
	if len(got) != len(want) {
		t.Fatalf("assignments = %#v, want roles %v", assignments, want)
	}
	for gearID, role := range want {
		if got[gearID] != role {
			t.Fatalf("assignments = %#v, want roles %v", assignments, want)
		}
	}
}

func assertGearActivities(t *testing.T, db *DB, want map[string]int) {
	t.Helper()
	for gearID, count := range want {
		var got int
		if err := db.Pool.QueryRow(context.Background(), `SELECT total_activities FROM gear WHERE id = $1`, gearID).Scan(&got); err != nil {
			t.Fatalf("load gear usage: %v", err)
		}
		if got != count {
			t.Fatalf("gear %s total_activities = %d, want %d", gearID, got, count)
		}
	}
}

func insertGearAssignmentTestActivity(t *testing.T, db *DB, userID, title string) string {
	t.Helper()
	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(context.Background(), `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', $3, $4, $5, 'private', 'complete', 600)`,
		activityID, userID, title, time.Now().UTC(), "hash-"+title+"-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})
	return activityID
}

func TestAddActivityGearAssignmentConfirmsRulePrimaryAsUserChoice(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Rule Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "rule-primary")
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'rule')`, userID, activityID, bike.ID); err != nil {
		t.Fatalf("insert rule primary: %v", err)
	}

	assignment, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "")
	if err != nil {
		t.Fatalf("re-add rule primary: %v", err)
	}
	if assignment.RoleKey != "primary" || assignment.GearID != bike.ID {
		t.Fatalf("assignment = %#v, want the bike as primary", assignment)
	}
	var source string
	var rows int
	if err := db.Pool.QueryRow(ctx, `
		SELECT max(source), count(*) FROM activity_gear_assignments WHERE activity_id = $1`, activityID).Scan(&source, &rows); err != nil {
		t.Fatalf("load assignment source: %v", err)
	}
	if rows != 1 || source != "user" {
		t.Fatalf("assignments = %d with source %q, want one user-confirmed primary", rows, source)
	}
}

func TestAddActivityGearAssignmentConcurrentAddsKeepOnePrimary(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bikeA, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Race Bike A", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike A: %v", err)
	}
	bikeB, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Race Bike B", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike B: %v", err)
	}

	addConcurrently := func(activityID string, gearIDs ...string) []*model.ActivityGearAssignment {
		t.Helper()
		results := make([]*model.ActivityGearAssignment, len(gearIDs))
		errs := make([]error, len(gearIDs))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, gearID := range gearIDs {
			wg.Go(func() {
				<-start
				results[i], errs[i] = db.AddActivityGearAssignment(ctx, userID, activityID, gearID, "")
			})
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("concurrent add %d: %v", i, err)
			}
		}
		return results
	}

	for round := range 5 {
		// Same gear twice: one primary row, both calls see it.
		sameActivity := insertGearAssignmentTestActivity(t, db, userID, fmt.Sprintf("race-same-%d", round))
		same := addConcurrently(sameActivity, bikeA.ID, bikeA.ID)
		if same[0].ID != same[1].ID || same[0].RoleKey != "primary" {
			t.Fatalf("same gear added twice = %#v / %#v, want one primary assignment", same[0], same[1])
		}

		// Two bikes: one becomes primary, the other additional; none is lost.
		pairActivity := insertGearAssignmentTestActivity(t, db, userID, fmt.Sprintf("race-pair-%d", round))
		addConcurrently(pairActivity, bikeA.ID, bikeB.ID)
		assignments, err := db.ListActivityGearAssignments(ctx, userID, pairActivity)
		if err != nil {
			t.Fatalf("ListActivityGearAssignments: %v", err)
		}
		roles := map[string]string{}
		for _, a := range assignments {
			roles[a.GearID] = a.RoleKey
		}
		primaries := 0
		for _, role := range roles {
			if role == "primary" {
				primaries++
			}
		}
		if len(assignments) != 2 || len(roles) != 2 || primaries != 1 {
			t.Fatalf("two bikes added concurrently = %#v, want both bikes with exactly one primary", assignments)
		}
	}
}

func TestAddActivityGearAssignmentAcceptsGearForOtherSports(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	skiPredicates := []gear.GearDefaultPredicate{{SportType: "alpine_skiing"}}
	skis, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Spare Skis", Type: "ski", ApplicableSportPredicates: &skiPredicates})
	if err != nil {
		t.Fatalf("CreateGear skis: %v", err)
	}
	if len(skis.ApplicableSportPredicates) != 1 || skis.ApplicableSportPredicates[0].SportType != "alpine_skiing" {
		t.Fatalf("stored ski predicates = %#v, want alpine_skiing only", skis.ApplicableSportPredicates)
	}

	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'gear-other-sport-act', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-os-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})

	// The sport fit only orders the picker; assigning is never refused.
	assignment, err := db.AddActivityGearAssignment(ctx, userID, activityID, skis.ID, "")
	if err != nil {
		t.Fatalf("add skis to a ride: %v", err)
	}
	if assignment.GearID != skis.ID {
		t.Fatalf("assignment = %#v, want the skis", assignment)
	}
}

func TestRemovePrimaryActivityGearPromotesSoleAdditionalBike(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	firstBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Lima Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear first bike: %v", err)
	}
	secondBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Mike Bike", Type: "bike.gravel"})
	if err != nil {
		t.Fatalf("CreateGear second bike: %v", err)
	}
	helmet, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "November Helmet", Type: "helmet"})
	if err != nil {
		t.Fatalf("CreateGear helmet: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "promote-sole")

	primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	for _, g := range []*model.Gear{secondBike, helmet} {
		if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, g.ID, ""); err != nil {
			t.Fatalf("add %s: %v", g.Name, err)
		}
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{firstBike.ID: "primary", secondBike.ID: "additional", helmet.ID: "worn"})

	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, primary.ID); err != nil {
		t.Fatalf("remove primary: %v", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{secondBike.ID: "primary", helmet.ID: "worn"})
	assertGearActivities(t, db, map[string]int{firstBike.ID: 0, secondBike.ID: 1, helmet.ID: 1})
}

func TestRemovePrimaryActivityGearKeepsChoiceWithTwoCandidates(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bikes := make([]*model.Gear, 3)
	for i, name := range []string{"Oscar Bike", "Papa Bike", "Quebec Bike"} {
		g, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatalf("CreateGear %s: %v", name, err)
		}
		bikes[i] = g
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "promote-two")

	primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, bikes[0].ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	for _, g := range bikes[1:] {
		if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, g.ID, ""); err != nil {
			t.Fatalf("add %s: %v", g.Name, err)
		}
	}

	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, primary.ID); err != nil {
		t.Fatalf("remove primary: %v", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{bikes[1].ID: "additional", bikes[2].ID: "additional"})
}

func TestRemovePrimaryActivityGearPromotionCountsGearOnce(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	firstBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Uniform Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear first bike: %v", err)
	}
	secondBike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Victor Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear second bike: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "promote-once")

	primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	// An imported "additional" row plus a "carried" row of the same bike.
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'additional', 'import'), ($1, $2, $3, 'carried', 'user')`,
		userID, activityID, secondBike.ID); err != nil {
		t.Fatalf("insert second bike rows: %v", err)
	}

	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, primary.ID); err != nil {
		t.Fatalf("remove primary: %v", err)
	}
	// One gear with two rows is one candidate: promoted, merged into one row.
	assertGearRoles(t, db, userID, activityID, map[string]string{secondBike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{firstBike.ID: 0, secondBike.ID: 1})

	var source string
	if err := db.Pool.QueryRow(ctx, `
		SELECT source FROM activity_gear_assignments WHERE activity_id = $1 AND role_key = 'primary'`, activityID).Scan(&source); err != nil {
		t.Fatalf("load promoted source: %v", err)
	}
	if source != "user" {
		t.Fatalf("promoted source = %q, want user so rules do not replace it", source)
	}
}

func TestRemovePrimaryActivityGearDoesNotPromoteRetiredGear(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	newGear := func(name string) *model.Gear {
		t.Helper()
		g, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatalf("CreateGear %s: %v", name, err)
		}
		return g
	}
	firstBike, retiredBike, activeBike := newGear("Whiskey Bike"), newGear("Xray Bike"), newGear("Yankee Bike")
	if err := db.UpdateGearStatus(ctx, retiredBike.ID, userID, "retired"); err != nil {
		t.Fatalf("retire bike: %v", err)
	}

	// The retired bike alone is not promoted.
	soleActivity := insertGearAssignmentTestActivity(t, db, userID, "promote-retired")
	primary, err := db.AddActivityGearAssignment(ctx, userID, soleActivity, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, soleActivity, retiredBike.ID, ""); err != nil {
		t.Fatalf("add retired bike: %v", err)
	}
	if err := db.RemoveActivityGearAssignment(ctx, userID, soleActivity, primary.ID); err != nil {
		t.Fatalf("remove primary: %v", err)
	}
	assertGearRoles(t, db, userID, soleActivity, map[string]string{retiredBike.ID: "additional"})

	// Next to an active bike, the retired one still counts: the choice stays
	// with the user.
	pairActivity := insertGearAssignmentTestActivity(t, db, userID, "promote-retired-pair")
	primary, err = db.AddActivityGearAssignment(ctx, userID, pairActivity, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	for _, g := range []*model.Gear{retiredBike, activeBike} {
		if _, err := db.AddActivityGearAssignment(ctx, userID, pairActivity, g.ID, ""); err != nil {
			t.Fatalf("add %s: %v", g.Name, err)
		}
	}
	if err := db.RemoveActivityGearAssignment(ctx, userID, pairActivity, primary.ID); err != nil {
		t.Fatalf("remove primary: %v", err)
	}
	assertGearRoles(t, db, userID, pairActivity, map[string]string{retiredBike.ID: "additional", activeBike.ID: "additional"})
}

func TestRemovePrimaryActivityGearRetiredFlags(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	newGear := func(name string) *model.Gear {
		t.Helper()
		g, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatalf("CreateGear %s: %v", name, err)
		}
		return g
	}
	removePrimary := func(activityID, primaryGearID, otherGearID string) {
		t.Helper()
		primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, primaryGearID, "")
		if err != nil {
			t.Fatalf("add primary: %v", err)
		}
		if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, otherGearID, ""); err != nil {
			t.Fatalf("add other bike: %v", err)
		}
		if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, primary.ID); err != nil {
			t.Fatalf("remove primary: %v", err)
		}
	}
	firstBike := newGear("Zulu Bike")

	// A gear row with a NULL is_retired flag is a candidate that counts as
	// active; the candidate query must not fail on it.
	nullFlagBike := newGear("Alfa Two Bike")
	nullActivity := insertGearAssignmentTestActivity(t, db, userID, "promote-null-retired")
	nullPrimary, err := db.AddActivityGearAssignment(ctx, userID, nullActivity, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add primary: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, nullActivity, nullFlagBike.ID, ""); err != nil {
		t.Fatalf("add other bike: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET is_retired = NULL WHERE id = $1`, nullFlagBike.ID); err != nil {
		t.Fatalf("clear is_retired: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `UPDATE gear SET is_retired = false WHERE id = $1`, nullFlagBike.ID)
	})
	candidate, err := solePrimaryCandidate(ctx, db.Pool, userID, nullActivity, nullPrimary.ID)
	if err != nil {
		t.Fatalf("solePrimaryCandidate with NULL is_retired: %v", err)
	}
	if candidate == nil || candidate.gearID != nullFlagBike.ID || candidate.retired {
		t.Fatalf("candidate = %#v, want the active bike %s", candidate, nullFlagBike.ID)
	}

	// status=retired alone marks the gear as retired.
	statusBike := newGear("Bravo Two Bike")
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET status = 'retired', is_retired = false WHERE id = $1`, statusBike.ID); err != nil {
		t.Fatalf("set status retired: %v", err)
	}
	statusActivity := insertGearAssignmentTestActivity(t, db, userID, "promote-status-retired")
	removePrimary(statusActivity, firstBike.ID, statusBike.ID)
	assertGearRoles(t, db, userID, statusActivity, map[string]string{statusBike.ID: "additional"})
}

func TestRemovePrimaryActivityGearIgnoresUnknownGearTypes(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Charlie Two Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike: %v", err)
	}
	legacy, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Delta Two Item", Type: "other"})
	if err != nil {
		t.Fatalf("CreateGear legacy item: %v", err)
	}
	// Gear stored with a type the schema no longer knows.
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET type = 'racket' WHERE id = $1`, legacy.ID); err != nil {
		t.Fatalf("set legacy type: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "promote-unknown-type")

	primary, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "")
	if err != nil {
		t.Fatalf("add bike: %v", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, legacy.ID, "additional"); err != nil {
		t.Fatalf("add legacy item: %v", err)
	}
	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, primary.ID); err != nil {
		t.Fatalf("remove primary: %v", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{legacy.ID: "additional"})
}

func TestRemoveActivityGearAssignmentUnknownIsNotFound(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := context.Background()

	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Romeo Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "remove-unknown")
	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove on empty activity = %v, want ErrNotFound", err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, ""); err != nil {
		t.Fatalf("add bike: %v", err)
	}
	if err := db.RemoveActivityGearAssignment(ctx, userID, activityID, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove unknown assignment = %v, want ErrNotFound", err)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{bike.ID: "primary"})
}

func TestAddActivityGearAssignmentReusesExistingBikeWhenPrimaryIsEmpty(t *testing.T) {
	db, userID := gearTestDB(t)
	ctx := t.Context()
	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Spare Bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	activityID := insertGearAssignmentTestActivity(t, db, userID, "reuse-assignment")
	existing, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "additional")
	if err != nil {
		t.Fatal(err)
	}
	added, err := db.AddActivityGearAssignment(ctx, userID, activityID, bike.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if added.ID != existing.ID || added.RoleKey != "primary" {
		t.Fatalf("got %s (%s), want primary on existing row %s", added.ID, added.RoleKey, existing.ID)
	}
	assertGearRoles(t, db, userID, activityID, map[string]string{bike.ID: "primary"})
	assertGearActivities(t, db, map[string]int{bike.ID: 1})
}

func TestActivityGearConcurrentAddAndPrimaryChange(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	first, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "First bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Second bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"remove", "correct"} {
		t.Run(action, func(t *testing.T) {
			for round := range 4 {
				id := insertGearAssignmentTestActivity(t, db, user, fmt.Sprintf("%s-%d", action, round))
				primary, err := db.AddActivityGearAssignment(ctx, user, id, first.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				start := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					<-start
					if action == "remove" {
						done <- db.RemoveActivityGearAssignment(ctx, user, id, primary.ID)
						return
					}
					_, err := SetUserPrimaryGearTx(ctx, db.Pool, user, second.ID, []string{id})
					done <- err
				}()
				close(start)
				added, addErr := db.AddActivityGearAssignment(ctx, user, id, second.ID, "")
				changeErr := <-done
				if addErr != nil || changeErr != nil {
					t.Fatalf("add: %v, %s: %v", addErr, action, changeErr)
				}
				if added.GearID != second.ID {
					t.Fatalf("returned gear %s, want %s", added.GearID, second.ID)
				}
				// Both serial orders leave the second bike as the only primary.
				assertGearRoles(t, db, user, id, map[string]string{second.ID: "primary"})
			}
		})
	}
}

func TestActivityGearLocksPendingGearBeforeAssignment(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	id := insertGearAssignmentTestActivity(t, db, user, "pending-gear-lock")
	pending, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Pending bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	requested, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "New bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET rule_pending_gear_ids=ARRAY[$1::uuid],
		rule_unavailable_sources=array_append(rule_unavailable_sources,'processing')
		WHERE id=$2 AND user_id=$3`, pending.ID, id, user); err != nil {
		t.Fatal(err)
	}
	err = db.changeAndRefreshKnownUsage(ctx, user, id, []string{requested.ID}, false, func(tx pgx.Tx) (bool, error) {
		// A second connection must already see the pending row locked
		// before the first transaction writes assignments or fires triggers.
		observerCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var lockedID string
		err := db.Pool.QueryRow(observerCtx, `SELECT id::text FROM gear WHERE id=$1 AND user_id=$2 FOR UPDATE NOWAIT`,
			pending.ID, user).Scan(&lockedID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			return false, fmt.Errorf("pending gear was not locked before assignment: %v", err)
		}
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDefaultGearPromotesExistingSecondary(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	id := insertGearAssignmentTestActivity(t, db, user, "default-gear")
	item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'additional','import')`, user, id, item.ID); err != nil {
		t.Fatal(err)
	}
	err = db.WithUserTx(ctx, user, func(tx pgx.Tx) error {
		return SetPrimaryGearForActivityIfUnsetTx(ctx, tx, id, item.ID, "rule")
	})
	if err != nil {
		t.Fatal(err)
	}
	assertGearRoles(t, db, user, id, map[string]string{item.ID: "primary"})
}

func TestActivityGearConflictRollbackAndCompatibleMerge(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	a, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Bike North", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Bike South", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	id := insertGearAssignmentTestActivity(t, db, user, "merge-values")
	primary, err := db.AddActivityGearAssignment(ctx, user, id, a.ID, "primary")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"additional", "carried"} {
		if _, err := db.AddActivityGearAssignment(ctx, user, id, b.ID, role); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, id); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE activity_gear_assignments SET distance_m_override=CASE role_key WHEN 'primary' THEN 50000 WHEN 'additional' THEN 20000 ELSE 35000 END WHERE activity_id=$1`)
	check := func(err error) {
		t.Helper()
		var conflict *GearAssignmentConflict
		if !errors.As(err, &conflict) || conflict.GearID != b.ID || conflict.Field != "distance_m_override" || len(conflict.Values) != 2 {
			t.Fatalf("expected distance conflict, got %v", err)
		}
		var intact bool
		if err := db.Pool.QueryRow(ctx, `SELECT count(*)=3 AND sum(distance_m_override)=105000 AND bool_or(id=$2 AND role_key='primary') FROM activity_gear_assignments WHERE activity_id=$1`, id, primary.ID).Scan(&intact); err != nil || !intact {
			t.Fatalf("assignment change was not rolled back: %v", err)
		}
	}
	_, err = db.AddActivityGearAssignment(ctx, user, id, b.ID, "primary")
	check(err)
	check(db.RemoveActivityGearAssignment(ctx, user, id, primary.ID))
	title := "must roll back"
	_, err = db.UpdateActivity(ctx, id, user, &model.ActivityUpdate{Title: &title, GearID: json.RawMessage(`"` + b.ID + `"`)})
	check(err)
	var changed bool
	if err := db.Pool.QueryRow(ctx, `SELECT title IS NOT DISTINCT FROM $2 FROM activities WHERE id=$1`, id, title).Scan(&changed); err != nil || changed {
		t.Fatalf("title changed on rejected patch: %v", err)
	}
	exec(`UPDATE activity_gear_assignments SET distance_m_override=NULL,moving_time_s_override=0,attributes='{"example":true}' WHERE activity_id=$1 AND role_key='carried'`)
	exec(`UPDATE activity_gear_assignments SET start_offset_s=CASE WHEN role_key='additional' THEN 600 END,end_offset_s=CASE WHEN role_key='carried' THEN 300 END WHERE activity_id=$1`)
	_, err = SetUserPrimaryGearTx(ctx, db.Pool, user, b.ID, []string{id})
	var conflict *GearAssignmentConflict
	if !errors.As(err, &conflict) || conflict.Field != "interval" {
		t.Fatalf("expected reversed interval conflict, got %v", err)
	}
	exec(`UPDATE activity_gear_assignments SET start_offset_s=100 WHERE activity_id=$1 AND role_key='additional'`)
	if _, err := SetUserPrimaryGearTx(ctx, db.Pool, user, b.ID, []string{id}); err != nil {
		t.Fatal(err)
	}
	assertGearRoles(t, db, user, id, map[string]string{b.ID: "primary"})
	var ok bool
	if err := db.Pool.QueryRow(ctx, `SELECT distance_m_override=20000 AND moving_time_s_override=0 AND attributes='{"example":true}' FROM activity_gear_assignments WHERE activity_id=$1`, id).Scan(&ok); err != nil || !ok {
		t.Fatalf("lost target values: %v", err)
	}
	for _, role := range []string{"worn", "carried"} {
		if _, err := db.AddActivityGearAssignment(ctx, user, id, b.ID, role); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE activity_gear_assignments SET source='import' WHERE activity_id=$1 AND role_key<>'primary'`)
	if _, err := db.AddActivityGearAssignment(ctx, user, id, a.ID, "primary"); err != nil {
		t.Fatal(err)
	}
	assertGearRoles(t, db, user, id, map[string]string{a.ID: "primary", b.ID: "worn"})
	if err := db.Pool.QueryRow(ctx, `SELECT source='user' AND start_offset_s=100 AND end_offset_s=300 FROM activity_gear_assignments WHERE activity_id=$1 AND gear_id=$2`, id, b.ID).Scan(&ok); err != nil || !ok {
		t.Fatalf("demotion lost protection or offsets: %v", err)
	}
	assertGearActivities(t, db, map[string]int{a.ID: 1, b.ID: 1})
}

func TestActivityGearAutomaticReplacement(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	newBike := func(name string) string {
		t.Helper()
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	a, b := newBike("First bike"), newBike("Second bike")
	for _, scenario := range []string{"stale removal", "protected roles", "confirmed role"} {
		t.Run(scenario, func(t *testing.T) {
			id := insertGearAssignmentTestActivity(t, db, user, scenario)
			importRole := func(item, role string) string {
				t.Helper()
				var key string
				err := db.Pool.QueryRow(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
					VALUES ($1,$2,$3,$4,'import') RETURNING id::text`, user, id, item, role).Scan(&key)
				if err != nil {
					t.Fatal(err)
				}
				return key
			}
			old := importRole(a, "primary")
			if scenario != "stale removal" {
				importRole(b, "additional")
			}
			switch scenario {
			case "protected roles":
				for _, role := range []string{"carried", "additional"} {
					if _, err := db.AddActivityGearAssignment(ctx, user, id, a, role); err != nil {
						t.Fatal(err)
					}
				}
			case "confirmed role":
				if _, err := db.AddActivityGearAssignment(ctx, user, id, b, "additional"); err != nil {
					t.Fatal(err)
				}
			}
			changed, err := db.applyRuleGearChange(ctx, user, id, b, false)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "stale removal" {
				if err := db.RemoveActivityGearAssignment(ctx, user, id, old); !errors.Is(err, ErrNotFound) {
					t.Fatalf("stale removal returned %v, want not found", err)
				}
				assertGearRoles(t, db, user, id, map[string]string{b: "primary"})
				return
			}
			if changed {
				t.Fatal("automatic replacement changed protected roles")
			}
			var count int
			want := 1
			if scenario == "protected roles" {
				want = 2
			}
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments WHERE activity_id=$1 AND source='user' AND role_key <> 'primary'`, id).Scan(&count); err != nil || count != want {
				t.Fatalf("protected secondary rows = %d, want %d: %v", count, want, err)
			}
		})
	}
}

// A primary gear the user or a fusion chose stays. The best imported item then
// joins the other items instead of being left out.
func TestImportedGearJoinsProtectedPrimary(t *testing.T) {
	for _, source := range []string{"user", "fusion"} {
		t.Run(source, func(t *testing.T) {
			db, user := gearTestDB(t)
			ctx := t.Context()
			var ids []string
			for _, gearType := range []string{"bike", "bike", "shoes"} {
				item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic " + gearType, Type: gearType})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, item.ID)
			}
			chosen, imported, shoes := ids[0], ids[1], ids[2]
			id := insertGearAssignmentTestActivity(t, db, user, "protected-primary")
			if _, err := SetPrimaryGearForActivityTx(ctx, db.Pool, id, chosen, source); err != nil {
				t.Fatal(err)
			}
			run := func(gearIDs ...string) {
				t.Helper()
				if _, err := db.BeginRuleGearImport(ctx, user, id, RecordedGear{Items: gearIDs}); err != nil {
					t.Fatal(err)
				}
				if err := db.FinishRuleGearImport(ctx, user, id, false); err != nil {
					t.Fatal(err)
				}
			}
			// Repeated or missing IDs still resolve to one recorded item,
			// which the protected primary replaced rather than supplemented.
			for _, candidateIDs := range [][]string{
				{imported},
				{imported, imported},
				{imported, uuid.NewString()},
				{imported, imported, uuid.NewString()},
			} {
				run(candidateIDs...)
				assertGearRoles(t, db, user, id, map[string]string{chosen: "primary"})
				assertGearActivities(t, db, map[string]int{chosen: 1, imported: 0, shoes: 0})
			}
			for range 2 {
				run(imported, shoes)
				assertGearRoles(t, db, user, id, map[string]string{chosen: "primary", imported: "additional", shoes: "worn"})
				assertGearActivities(t, db, map[string]int{chosen: 1, imported: 1, shoes: 1})
			}
			var kept string
			if err := db.Pool.QueryRow(ctx, `SELECT source FROM activity_gear_assignments WHERE activity_id=$1 AND role_key='primary'`, id).Scan(&kept); err != nil || kept != source {
				t.Fatalf("primary source = %q, want %q: %v", kept, source, err)
			}
		})
	}
}

func TestImportedAdditionalGearKeepsPrimaryAndCountsOnce(t *testing.T) {
	db, user := gearTestDB(t)
	_, stranger := gearTestDB(t)
	ctx := t.Context()
	newGear := func(owner, name, gearType string) string {
		t.Helper()
		item, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: name, Type: gearType})
		if err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	bike, second, shoes := newGear(user, "Synthetic bike", "bike"), newGear(user, "Second bike", "bike"), newGear(user, "Synthetic shoes", "shoes")
	foreign := newGear(stranger, "Foreign shoes", "shoes")
	link := func(id string) {
		t.Helper()
		// The primary and a repeated item must not add further rows.
		for range 2 {
			if _, err := db.BeginRuleGearImport(ctx, user, id, RecordedGear{Items: []string{bike, second, shoes, bike, shoes, foreign}}); err != nil {
				t.Fatal(err)
			}
			if err := db.FinishRuleGearImport(ctx, user, id, false); err != nil {
				t.Fatal(err)
			}
		}
	}

	id := insertGearAssignmentTestActivity(t, db, user, "several-imported")
	link(id)
	assertGearRoles(t, db, user, id, map[string]string{bike: "primary", second: "additional", shoes: "worn"})
	assertGearActivities(t, db, map[string]int{bike: 1, second: 1, shoes: 1, foreign: 0})

	// The user lists the best match in another role and chose no primary.
	// The import must not hand the primary role to a lower-ranked item.
	manual := insertGearAssignmentTestActivity(t, db, user, "manual-secondary")
	if _, err := db.AddActivityGearAssignment(ctx, user, manual, bike, "carried"); err != nil {
		t.Fatal(err)
	}
	link(manual)
	assertGearRoles(t, db, user, manual, map[string]string{bike: "carried", second: "additional", shoes: "worn"})
	assertGearActivities(t, db, map[string]int{bike: 2, second: 2, shoes: 2, foreign: 0})
}

// Deleted gear must not cost the remaining items their primary role or usage.
func TestBackfillActivityGearIgnoresDeletedPrimary(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	id := insertGearAssignmentTestActivity(t, db, user, "deleted-primary")
	var ids []string
	for _, gearType := range []string{"bike", "shoes", "helmet"} {
		item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic " + gearType, Type: gearType})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	if _, err := db.DeleteGear(ctx, user, ids[0]); err != nil {
		t.Fatal(err)
	}
	if gear, err := db.BackfillActivityGear(ctx, user, id, ids[:1]); err != nil || gear.Linked {
		t.Fatalf("only deleted gear: linked=%v err=%v", gear.Linked, err)
	}
	if gear, err := db.BackfillActivityGear(ctx, user, id, ids); err != nil || !gear.Linked {
		t.Fatalf("linked=%v err=%v", gear.Linked, err)
	}
	assertGearRoles(t, db, user, id, map[string]string{ids[1]: "primary", ids[2]: secondaryActivityGearRole("helmet")})
	assertGearActivities(t, db, map[string]int{ids[1]: 1, ids[2]: 1})
}

// Adding backfilled gear by hand reuses its assignment.
func TestAddGearAfterBackfillKeepsOneAssignment(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	id := insertGearAssignmentTestActivity(t, db, user, "backfilled-gear")
	item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic shoes", Type: "shoes"})
	if err != nil {
		t.Fatal(err)
	}
	if gear, err := db.BackfillActivityGear(ctx, user, id, []string{item.ID}); err != nil || !gear.Linked {
		t.Fatalf("linked=%v err=%v", gear.Linked, err)
	}
	if _, err := db.AddActivityGearAssignment(ctx, user, id, item.ID, ""); err != nil {
		t.Fatal(err)
	}
	assertGearRoles(t, db, user, id, map[string]string{item.ID: "primary"})
	assertGearActivities(t, db, map[string]int{item.ID: 1})
}

func TestBackfillActivityGearCountsMultisportOnce(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	parent := insertGearAssignmentTestActivity(t, db, user, "multisport-parent")
	leg := insertGearAssignmentTestActivity(t, db, user, "multisport-leg")
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET parent_id=$2 WHERE id=$1`, leg, parent); err != nil {
		t.Fatal(err)
	}
	item, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Other synthetic bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	shoes, err := db.CreateGear(ctx, user, &model.GearCreate{Name: "Synthetic shoes", Type: "shoes"})
	if err != nil {
		t.Fatal(err)
	}
	backfill := func(id, gearID string, want bool) {
		t.Helper()
		if gear, err := db.BackfillActivityGear(ctx, user, id, []string{gearID}); err != nil || gear.Linked != want {
			t.Fatalf("linked=%v err=%v, want %v", gear.Linked, err, want)
		}
	}
	backfill(parent, item.ID, false)
	assertGearRoles(t, db, user, parent, nil)

	// A bike on the whole recording already covers the legs.
	if _, err := db.AddActivityGearAssignment(ctx, user, parent, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{item.ID, other.ID} {
		backfill(leg, id, false)
		assertGearRoles(t, db, user, leg, nil)
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE activity_id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	// Unlike gear does not keep a leg from getting its own.
	if _, err := db.AddActivityGearAssignment(ctx, user, parent, shoes.ID, ""); err != nil {
		t.Fatal(err)
	}
	backfill(leg, shoes.ID, false)
	backfill(leg, item.ID, true)
	assertGearRoles(t, db, user, leg, map[string]string{item.ID: "primary"})
}
