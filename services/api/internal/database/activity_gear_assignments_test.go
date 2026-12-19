package database

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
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

func TestAddActivityGearAssignmentExplicitPrimaryReplaces(t *testing.T) {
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

	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'gear-replace-primary-act', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-rp-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})

	if _, err := db.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, ""); err != nil {
		t.Fatalf("add old bike: %v", err)
	}
	replaced, err := db.AddActivityGearAssignment(ctx, userID, activityID, secondBike.ID, "primary")
	if err != nil {
		t.Fatalf("add new bike as primary: %v", err)
	}
	if replaced.GearID != secondBike.ID || replaced.RoleKey != "primary" {
		t.Fatalf("explicit primary = %#v, want new bike as primary", replaced)
	}
	assignments, err := db.ListActivityGearAssignments(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	if len(assignments) != 1 || assignments[0].GearID != secondBike.ID {
		t.Fatalf("assignments = %#v, want only the new primary bike", assignments)
	}
	var oldActivities, newActivities int
	if err := db.Pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, firstBike.ID).Scan(&oldActivities); err != nil {
		t.Fatalf("load old bike usage: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT total_activities FROM gear WHERE id = $1`, secondBike.ID).Scan(&newActivities); err != nil {
		t.Fatalf("load new bike usage: %v", err)
	}
	if oldActivities != 0 || newActivities != 1 {
		t.Fatalf("usage old=%d new=%d, want the replaced bike refreshed to 0 and the new one at 1", oldActivities, newActivities)
	}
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
