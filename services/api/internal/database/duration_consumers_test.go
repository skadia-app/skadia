package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Use unequal totals so a moving-first substitution cannot go unnoticed.
func TestDurationConsumers(t *testing.T) {
	ctx := t.Context()
	db, user := activitiesParentTestDB(t)
	var id, workout string
	if err := db.Pool.QueryRow(ctx, `WITH w AS (
 INSERT INTO workouts(user_id,name,source_hash) VALUES($1,'Intervals','synthetic') RETURNING id)
 INSERT INTO activities(user_id,sport_type,started_at,ended_at,elapsed_time_s,moving_time_s,workout_id,has_gps,start_location)
 SELECT $1,'running',now()-interval '8 hours',now(),28800,1800,id,true,ST_SetSRID(ST_MakePoint(1,2),4326) FROM w
 RETURNING id,workout_id`, user).Scan(&id, &workout); err != nil {
		t.Fatal(err)
	}
	check := func(name string, v *int, want int) {
		t.Helper()
		if v == nil || *v != want {
			t.Errorf("%s: got %v, want %d", name, v, want)
		}
	}
	detail, err := db.GetActivity(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	check("detail", detail.ElapsedTimeS, 28800)
	page, err := db.ListActivities(ctx, user, "", 5, "elapsed_time_s", "desc", model.ActivityFilters{})
	if err != nil || len(page.Activities) != 1 {
		t.Fatalf("list: %v %v", page, err)
	}
	check("list", page.Activities[0].ElapsedTimeS, 28800)
	check("list movement", page.Activities[0].MovingTimeS, 1800)
	preview, err := db.GetTrackPreviews(ctx, user, model.TrackPreviewsRequest{ActivityIDs: []string{id}, Limit: 1})
	if err != nil || len(preview.Items) != 1 {
		t.Fatalf("preview: %v %v", preview, err)
	}
	check("preview", preview.Items[0].ElapsedTimeS, 28800)
	check("preview movement", preview.Items[0].MovingTimeS, 1800)
	_, _, refs, err := db.GetWorkout(ctx, workout, user)
	if err != nil || len(refs) != 1 {
		t.Fatalf("workout: %v %v", refs, err)
	}
	check("workout", refs[0].ElapsedTimeS, 28800)
	input, err := db.GetActivityAsMap(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	assertRuleInputFields(t, input, map[string]any{"elapsed_time_s": 28800, "moving_time_s": 1800, "moving_ratio": 6.25})
	stats, err := db.GetLifetimeStats(ctx, user, OutingFilter{})
	if err != nil || stats.TotalElapsedTimeS != 28800 || stats.TotalMovingTimeS != 1800 {
		t.Fatalf("lifetime: %+v %v", stats, err)
	}
	weather, err := db.WeatherBackfillInput(ctx, user, id)
	if err != nil || weather == nil || weather.ElapsedTimeS != 28800 {
		t.Fatalf("weather: %+v %v", weather, err)
	}
	info, err := db.GetBestEffortActivityInfo(ctx, id)
	if err != nil || info == nil {
		t.Fatalf("effort input: %v %v", info, err)
	}
	best := bestefforts.ComputeSuperlative(bestefforts.Category{Key: "sup_longest_duration"}, 0, 0, 0, float64(info.ElapsedTimeS), 0)
	if best == nil || best.ValueNumeric != 28800 {
		t.Fatalf("longest: %+v", best)
	}
}

func TestDurationGroupMembers(t *testing.T) {
	db := groupRefreshTestDB(t)
	f := setupGroupRefreshFixture(t, db)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET moving_time_s=600 WHERE user_id=$1`, f.userID); err != nil {
		t.Fatal(err)
	}
	members, err := db.GetRecordingGroupMembers(t.Context(), f.groupID)
	if err != nil || len(members) != 2 {
		t.Fatalf("members: %+v %v", members, err)
	}
	want := map[string]int{f.primaryID: 3600, f.secondaryID: 3500}
	for _, m := range members {
		if m.ElapsedTimeS == nil || *m.ElapsedTimeS != want[m.ActivityID] {
			t.Fatalf("member: %+v", m)
		}
	}
}
