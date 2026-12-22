package database

import (
	"context"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func activitiesParentTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(func() { pool.Close() })

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "activity-parent-"+userID[:8], "activity-parent-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	return &DB{Pool: pool}, userID
}

func TestInsertActivityWithParentPersistsVirtualModifier(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	parentID := uuid.NewString()

	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID:        parentID,
		UserID:    userID,
		SportType: "multisport",
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("InsertMultisportParent: %v", err)
	}

	child, err := db.InsertActivityWithParent(ctx, userID, &model.ActivityData{
		SportType: "cycling",
		StartedAt: time.Now().UTC(),
		IsVirtual: true,
	}, parentID)
	if err != nil {
		t.Fatalf("InsertActivityWithParent: %v", err)
	}

	if !child.IsVirtual || !child.ExcludeFromHeatmap {
		t.Fatalf("returned child virtual=%v exclude_from_heatmap=%v, want true/true", child.IsVirtual, child.ExcludeFromHeatmap)
	}
	children, err := db.GetChildActivities(ctx, parentID)
	if err != nil {
		t.Fatalf("GetChildActivities: %v", err)
	}
	if len(children) != 1 || !children[0].IsVirtual || !children[0].ExcludeFromHeatmap {
		t.Fatalf("stored child = %+v, want virtual child excluded from heatmap", children)
	}
}

func TestAggregateParentMetricsRollsUpModifiers(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	parentID := uuid.NewString()

	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID:        parentID,
		UserID:    userID,
		SportType: "multisport",
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("InsertMultisportParent: %v", err)
	}

	for _, data := range []*model.ActivityData{
		{SportType: "cycling", StartedAt: time.Now().UTC(), IsIndoor: true, IsElectric: true, IsVirtual: true, HasGPS: false},
		{SportType: "running", StartedAt: time.Now().UTC(), IsIndoor: true, IsElectric: false, IsVirtual: false, HasGPS: true},
	} {
		if _, err := db.InsertActivityWithParent(ctx, userID, data, parentID); err != nil {
			t.Fatalf("InsertActivityWithParent: %v", err)
		}
	}

	if _, err := db.AggregateParentMetrics(ctx, parentID); err != nil {
		t.Fatalf("AggregateParentMetrics: %v", err)
	}
	parent, err := db.GetActivity(ctx, parentID)
	if err != nil {
		t.Fatalf("GetActivity parent: %v", err)
	}
	if parent.IsCommute {
		t.Error("commute flag set although no leg is a commute")
	}
	if !parent.IsIndoor || !parent.IsElectric || !parent.IsVirtual || !parent.ExcludeFromHeatmap || !parent.HasGPS {
		t.Fatalf("parent modifiers indoor/electric/virtual/heatmap/gps = %v/%v/%v/%v/%v, want all true",
			parent.IsIndoor, parent.IsElectric, parent.IsVirtual, parent.ExcludeFromHeatmap, parent.HasGPS)
	}
}

func TestRecordingTakesCommuteOnlyFromNewLegs(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	hash := uuid.NewString()
	parent := &model.Activity{
		ID: uuid.NewString(), UserID: userID, SportType: "multisport",
		StartedAt: time.Now().UTC(), FileHash: &hash, ImportPendingHash: &hash,
	}
	if err := db.InsertMultisportParent(ctx, parent); err != nil {
		t.Fatal(err)
	}
	leg, err := db.InsertActivityWithParent(ctx, userID, &model.ActivityData{
		SportType: "cycling", StartedAt: parent.StartedAt, IsCommute: true,
	}, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	children, err := db.GetChildActivities(ctx, parent.ID)
	if err != nil || len(children) != 1 || !leg.IsCommute || !children[0].IsCommute {
		t.Fatalf("inserted leg commute=%v, stored legs %+v, error %v", leg.IsCommute, children, err)
	}
	aggregated := func() bool {
		t.Helper()
		if _, err := db.AggregateParentMetrics(ctx, parent.ID); err != nil {
			t.Fatal(err)
		}
		stored, err := db.GetActivity(ctx, parent.ID)
		if err != nil {
			t.Fatal(err)
		}
		return stored.IsCommute
	}
	if !aggregated() {
		t.Fatal("imported recording did not take the commute flag of its leg")
	}
	// The second state is that of a recording whose file is being replaced.
	for _, pending := range []*string{nil, new(uuid.NewString())} {
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET import_pending_hash = $2, is_commute = false WHERE id = $1`, parent.ID, pending); err != nil {
			t.Fatal(err)
		}
		if aggregated() {
			t.Fatalf("a refresh of the totals changed the commute flag of the recording, file pending = %v", pending != nil)
		}
	}
}

func TestGetChildActivitiesReturnsTitleManualFlag(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	parentID := uuid.NewString()

	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID:        parentID,
		UserID:    userID,
		SportType: "multisport",
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("InsertMultisportParent: %v", err)
	}

	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (user_id, sport_type, title, title_auto, title_is_manual, started_at, parent_id)
		VALUES ($1, 'hiking', 'Manual child', 'Generated child', true, now(), $2)`,
		userID, parentID); err != nil {
		t.Fatalf("insert child: %v", err)
	}

	children, err := db.GetChildActivities(ctx, parentID)
	if err != nil {
		t.Fatalf("GetChildActivities: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("children len = %d, want 1", len(children))
	}
	if !children[0].TitleIsManual {
		t.Fatal("TitleIsManual = false, want true")
	}
}

func TestGetChildActivitiesUsesDisplayTitlePolicy(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := context.Background()
	parentID := uuid.NewString()

	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID:        parentID,
		UserID:    userID,
		SportType: "multisport",
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("InsertMultisportParent: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO user_enrichment_settings (user_id, auto_title_display_policy)
		VALUES ($1, 'auto_first')`, userID); err != nil {
		t.Fatalf("insert settings: %v", err)
	}

	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (user_id, sport_type, title, title_auto, title_is_manual, started_at, parent_id)
		VALUES ($1, 'hiking', 'Source child', 'Generated child', false, now(), $2)`,
		userID, parentID); err != nil {
		t.Fatalf("insert child: %v", err)
	}

	children, err := db.GetChildActivities(ctx, parentID)
	if err != nil {
		t.Fatalf("GetChildActivities: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("children len = %d, want 1", len(children))
	}
	if children[0].DisplayTitle == nil || *children[0].DisplayTitle != "Generated child" {
		t.Fatalf("DisplayTitle = %#v, want Generated child", children[0].DisplayTitle)
	}
	if children[0].Title == nil || *children[0].Title != "Source child" {
		t.Fatalf("Title = %#v, want raw source title", children[0].Title)
	}
}

func TestAggregateParentMetricsRecordingWindow(t *testing.T) {
	db, uid := activitiesParentTestDB(t)
	ctx := context.Background()
	start := time.Date(2025, 3, 1, 6, 0, 0, 0, time.UTC)
	parent := uuid.NewString()
	if err := db.InsertMultisportParent(ctx, &model.Activity{ID: parent, UserID: uid, SportType: "multisport", StartedAt: start.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	add := func(from, seconds int, timer *int) string {
		at := start.Add(time.Duration(from) * time.Second)
		child, err := db.InsertActivityWithParent(ctx, uid, &model.ActivityData{SportType: "running", StartedAt: at, EndedAt: at.Add(time.Duration(seconds) * time.Second), ElapsedTimeS: seconds, MovingTimeS: seconds, TimerTimeS: timer}, parent)
		if err != nil {
			t.Fatal(err)
		}
		return child.ID
	}
	check := func(elapsed, moving int, timer *int) {
		t.Helper()
		if _, err := db.AggregateParentMetrics(ctx, parent); err != nil {
			t.Fatal(err)
		}
		var ok bool
		err := db.Pool.QueryRow(ctx, `SELECT started_at=$2 AND ended_at IS NOT DISTINCT FROM $3 AND elapsed_time_s=$4 AND moving_time_s=$5 AND timer_time_s IS NOT DISTINCT FROM $6 FROM activities WHERE id=$1`, parent, start, start.Add(time.Duration(elapsed)*time.Second), elapsed, moving, timer).Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("expected span %d moving %d timer %v, err=%v", elapsed, moving, timer, err)
		}
	}
	add(0, 600, new(600))
	id := add(300, 600, new(300))
	check(900, 900, nil)
	if err := db.InsertActivityEvents(ctx, id, []model.EventRecord{{Timestamp: start.Add(300 * time.Second), EventType: 4}, {Timestamp: start.Add(600 * time.Second), EventType: 0}}); err != nil {
		t.Fatal(err)
	}
	check(900, 900, new(900))
	add(3600, 100, new(80))
	check(3700, 1000, new(980))
	add(3800, 100, nil)
	check(3900, 1100, nil)
}

func TestDeletedLegLeavesParentTotals(t *testing.T) {
	db, uid := activitiesParentTestDB(t)
	ctx := t.Context()
	start := time.Date(2025, 3, 1, 6, 0, 0, 0, time.UTC)
	parent := uuid.NewString()
	if err := db.InsertMultisportParent(ctx, &model.Activity{ID: parent, UserID: uid, SportType: "multisport", StartedAt: start}); err != nil {
		t.Fatal(err)
	}
	var legs []string
	for i, meters := range []float64{1000, 20000, 5000} {
		at := start.Add(time.Duration(i) * time.Hour)
		leg, err := db.InsertActivityWithParent(ctx, uid, &model.ActivityData{SportType: "running", StartedAt: at, EndedAt: at.Add(30 * time.Minute),
			ElapsedTimeS: 1800, MovingTimeS: 1700, TimerTimeS: new(1750), DistanceM: meters}, parent)
		if err != nil {
			t.Fatal(err)
		}
		legs = append(legs, leg.ID)
	}
	if _, err := db.AggregateParentMetrics(ctx, parent); err != nil {
		t.Fatal(err)
	}
	gear := insertGearForUsageTest(t, db, uid, "Parent gear")
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','manual')`, uid, parent, gear); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateGearStatsOwnerVerified(ctx, gear); err != nil {
		t.Fatal(err)
	}
	check := func(label string, distance, elapsed, gearDistance, gearSeconds float64) {
		t.Helper()
		var d, e, gd, gs float64
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(a.distance_m,-1),COALESCE(a.elapsed_time_s,-1),g.total_distance_m,g.total_time_s
			FROM activities a, gear g WHERE a.id=$1 AND g.id=$2`, parent, gear).Scan(&d, &e, &gd, &gs); err != nil {
			t.Fatal(err)
		}
		if d != distance || e != elapsed || gd != gearDistance || gs != gearSeconds {
			t.Fatalf("%s: parent %v m %v s, gear %v m %v s; want %v %v %v %v", label, d, e, gd, gs, distance, elapsed, gearDistance, gearSeconds)
		}
	}
	// Gear hours follow the timer; the parent's duration has long breaks.
	check("all legs", 26000, 9000, 26000, 5250)
	if err := db.DeleteActivity(ctx, uid, legs[2]); err != nil {
		t.Fatal(err)
	}
	check("two legs", 21000, 5400, 21000, 3500)
	if _, err := db.DeleteActivities(ctx, uid, legs[:1]); err != nil {
		t.Fatal(err)
	}
	check("one leg", 20000, 1800, 20000, 1750)
	if _, err := db.DeleteActivities(ctx, uid, legs[1:2]); err != nil {
		t.Fatal(err)
	}
	check("no legs", -1, -1, 0, 0)
	if aggregated, err := db.AggregateParentMetrics(ctx, parent); err != nil || aggregated {
		t.Fatalf("aggregated=%v err=%v without legs", aggregated, err)
	}
}
