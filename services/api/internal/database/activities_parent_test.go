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

	if !child.IsVirtual || !child.Counting.Excluded("heatmap") {
		t.Fatalf("returned child virtual=%v exclude_from_heatmap=%v, want true/true", child.IsVirtual, child.Counting.Excluded("heatmap"))
	}
	children, err := db.GetChildActivities(ctx, parentID)
	if err != nil {
		t.Fatalf("GetChildActivities: %v", err)
	}
	if len(children) != 1 || !children[0].IsVirtual || !children[0].Counting.Excluded("heatmap") {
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
		{SportType: "running", StartedAt: time.Now().UTC(), IsIndoor: true, IsElectric: false, IsVirtual: true, HasGPS: true},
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
	if !parent.IsIndoor || !parent.IsElectric || !parent.IsVirtual || !parent.Counting.Excluded("heatmap") || !parent.HasGPS {
		t.Fatalf("parent modifiers indoor/electric/virtual/heatmap/gps = %v/%v/%v/%v/%v, want all true",
			parent.IsIndoor, parent.IsElectric, parent.IsVirtual, parent.Counting.Excluded("heatmap"), parent.HasGPS)
	}
}

func TestTotalsLeaveTheCommuteFlagOfARecording(t *testing.T) {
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
	if err := db.SetRecordingCommute(ctx, userID, parent.ID); err != nil {
		t.Fatal(err)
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
		t.Fatal("imported recording did not become a commute")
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

// The day of a multisport activity is that of its first leg, also when legs
// follow in another zone, and it stays when no leg has a zone.
func TestMultisportActivityHasZoneOfFirstLeg(t *testing.T) {
	db, uid := activitiesParentTestDB(t)
	ctx := t.Context()
	start := time.Date(2025, 3, 1, 23, 30, 0, 0, time.UTC)
	parent := uuid.NewString()
	if err := db.InsertMultisportParent(ctx, &model.Activity{ID: parent, UserID: uid, SportType: "multisport", StartedAt: start}); err != nil {
		t.Fatal(err)
	}
	var legs []string
	for i := range 3 {
		at := start.Add(time.Duration(i) * time.Hour)
		leg, err := db.InsertActivityWithParent(ctx, uid, &model.ActivityData{SportType: "running", StartedAt: at, EndedAt: at.Add(30 * time.Minute)}, parent)
		if err != nil {
			t.Fatal(err)
		}
		legs = append(legs, leg.ID)
	}
	zones := func(first, second, third any) {
		t.Helper()
		for i, zone := range []any{first, second, third} {
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET timezone = $2 WHERE id = $1`, legs[i], zone); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(label, want string) {
		t.Helper()
		var zone string
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(timezone, '') FROM activities WHERE id = $1`, parent).Scan(&zone); err != nil {
			t.Fatal(err)
		}
		if zone != want {
			t.Errorf("%s: zone %q, want %q", label, zone, want)
		}
	}
	aggregate := func() {
		t.Helper()
		if _, err := db.AggregateParentMetrics(ctx, parent); err != nil {
			t.Fatal(err)
		}
	}
	aggregate()
	check("legs without zones", "")
	zones("", "Europe/Berlin", "Europe/London")
	aggregate()
	check("first leg without a zone", "Europe/Berlin")
	days, err := db.GetActiveDays(ctx, uid)
	if want := time.Date(2025, 3, 2, 0, 0, 0, 0, time.UTC); err != nil || len(days) != 1 || !days[0].Equal(want) {
		t.Errorf("active days = %v, err = %v; want %v", days, err, want)
	}
	zones("Mars/Base", nil, nil)
	aggregate()
	check("unknown zone", "Europe/Berlin")
	zones("Mars/Base", "Asia/Tokyo", nil)
	aggregate()
	check("next leg after an unknown zone", "Asia/Tokyo")

	// A zone set later reaches the whole at once, but only from the first leg.
	zones(nil, nil, "Europe/London")
	for _, step := range []struct {
		leg        int
		zone, want string
	}{{1, "Asia/Tokyo", "Asia/Tokyo"}, {2, "Europe/Rome", "Asia/Tokyo"}, {0, "Europe/Vienna", "Europe/Vienna"}} {
		if err := db.SetActivityTimezone(ctx, uid, legs[step.leg], step.zone); err != nil {
			t.Fatal(err)
		}
		check("leg "+step.zone, step.want)
	}

	// A zone for the whole itself does not replace that of its legs, and a parent
	// in another account is no whole of the leg.
	if n, err := db.SetActivityTimezones(ctx, uid, map[string]string{parent: "Asia/Tokyo"}); err != nil || n != 1 {
		t.Errorf("updated %d activities, err = %v; want the whole", n, err)
	}
	check("zone for the whole", "Europe/Vienna")
	other := insertGearVisibilityUser(t, db)
	foreign, err := db.InsertActivityWithParent(ctx, other, &model.ActivityData{SportType: "running", StartedAt: start, EndedAt: start}, parent)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.SetActivityTimezones(ctx, other, map[string]string{foreign.ID: "Asia/Tokyo"}); err != nil || n != 1 {
		t.Errorf("updated %d activities, err = %v; want the leg", n, err)
	}
	check("leg of another account", "Europe/Vienna")

	// Of two calls at the same time, the later one sees the zone the other stored
	// for the first leg.
	zones(nil, nil, nil)
	first, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	var pid int
	if err := first.QueryRow(ctx, `UPDATE activities SET timezone = 'Europe/Vienna' WHERE id = $1 RETURNING pg_backend_pid()`, parent).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(ctx, `UPDATE activities SET timezone = 'Europe/Vienna' WHERE id = $1`, legs[0]); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		updated int
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		updated, err := db.SetActivityTimezones(ctx, uid, map[string]string{legs[2]: "Asia/Tokyo"})
		done <- outcome{updated, err}
	}()
	waiting, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for blocked := false; !blocked; time.Sleep(10 * time.Millisecond) {
		if err := db.Pool.QueryRow(waiting, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || got.updated != 1 {
		t.Errorf("updated %d activities, err = %v; want the leg only", got.updated, got.err)
	}
	check("parallel calls", "Europe/Vienna")
}
