package database

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// An exclusion of an activity that is not virtual was chosen by the user.
func TestHeatmapExclusionSurvivesOtherChanges(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Second)

	insert := func(t *testing.T, virtual bool) string {
		t.Helper()
		act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
			SportType: "cycling", SubType: "road", IsVirtual: virtual, FileFormat: "gpx",
			FileHash: uuid.NewString(), StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, act.ID); err != nil {
			t.Fatal(err)
		}
		return act.ID
	}
	replace := func(t *testing.T, id string) {
		t.Helper()
		if err := db.ReplaceActivityMetrics(ctx, userID, id, &model.ActivityData{
			SportType: "cycling", SubType: "mountain", FileFormat: "gpx", FileHash: uuid.NewString(),
			StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60,
		}, true, false); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(t *testing.T, id string) {
		t.Helper()
		if _, err := db.UpdateActivity(ctx, id, userID, &model.ActivityUpdate{IsVirtual: new(false)}); err != nil {
			t.Fatal(err)
		}
	}
	group := func(virtual *bool) func(*testing.T, string) {
		return func(t *testing.T, id string) {
			t.Helper()
			var groupID string
			if err := db.Pool.QueryRow(ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id::text`, userID).Scan(&groupID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2), ($1, $3)`,
				groupID, id, insert(t, false)); err != nil {
				t.Fatal(err)
			}
			if _, err := db.SetRecordingGroupSportType(ctx, userID, groupID, RecordingGroupSportTuple{SportType: "running", IsVirtual: virtual}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Only a choice of the user takes back the exclusion that came with the
	// virtual flag. An import cannot tell it from one set by hand.
	for _, tt := range []struct {
		name                      string
		change                    func(*testing.T, string)
		virtual                   bool
		wantVirtual, wantExcluded bool
	}{
		{"replace the recording", replace, false, false, true},
		{"replace a virtual recording", replace, true, false, true},
		{"edit", edit, false, false, true},
		{"edit a virtual activity", edit, true, false, false},
		{"choose the sport of a group", group(nil), false, false, true},
		{"choose a real sport for a group", group(new(false)), false, false, true},
		{"choose a real sport for a virtual group", group(new(false)), true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := insert(t, tt.virtual)
			tt.change(t, id)
			got, err := db.GetActivity(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if got.IsVirtual != tt.wantVirtual || got.Counting.Excluded("heatmap") != tt.wantExcluded {
				t.Fatalf("virtual/excluded = %v/%v, want %v/%v", got.IsVirtual, got.Counting.Excluded("heatmap"), tt.wantVirtual, tt.wantExcluded)
			}
		})
	}
}

func TestReplacingWithVirtualRecordingExcludesFromHeatmap(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	recording := func(virtual bool) *model.ActivityData {
		start := time.Now().UTC().Truncate(time.Second)
		return &model.ActivityData{
			SportType: "cycling", SubType: "road", IsVirtual: virtual, FileFormat: "gpx",
			FileHash: uuid.NewString(), StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60,
		}
	}
	act, err := db.InsertActivity(ctx, userID, recording(false))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceActivityMetrics(ctx, userID, act.ID, recording(true), true, false); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetActivity(ctx, act.ID)
	if err != nil {
		t.Fatal(err)
	}
	if act.Counting.Excluded("heatmap") || !got.IsVirtual || !got.Counting.Excluded("heatmap") {
		t.Fatalf("excluded before = %v, virtual/excluded after = %v/%v, want false, true/true", act.Counting.Excluded("heatmap"), got.IsVirtual, got.Counting.Excluded("heatmap"))
	}
}

func TestAggregateParentMetricsKeepsHeatmapExclusion(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	parentID := uuid.NewString()
	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID: parentID, UserID: userID, SportType: "multisport", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertActivityWithParent(ctx, userID, &model.ActivityData{
		SportType: "cycling", StartedAt: time.Now().UTC(), HasGPS: true,
	}, parentID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, parentID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AggregateParentMetrics(ctx, parentID); err != nil {
		t.Fatal(err)
	}
	parent, err := db.GetActivity(ctx, parentID)
	if err != nil {
		t.Fatal(err)
	}
	if parent.IsVirtual || !parent.Counting.Excluded("heatmap") {
		t.Fatalf("virtual/excluded = %v/%v, want false/true", parent.IsVirtual, parent.Counting.Excluded("heatmap"))
	}
}

// A virtual leg must not take the legs recorded outdoors off the heatmap.
func TestAggregateParentMetricsVirtualOnlyIfAllLegsAre(t *testing.T) {
	db, userID := activitiesParentTestDB(t)
	ctx := t.Context()
	parentID := uuid.NewString()
	if err := db.InsertMultisportParent(ctx, &model.Activity{
		ID: parentID, UserID: userID, SportType: "multisport", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	for _, virtual := range []bool{true, false} {
		if _, err := db.InsertActivityWithParent(ctx, userID, &model.ActivityData{
			SportType: "cycling", StartedAt: time.Now().UTC(), IsVirtual: virtual,
		}, parentID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AggregateParentMetrics(ctx, parentID); err != nil {
			t.Fatal(err)
		}
		parent, err := db.GetActivity(ctx, parentID)
		if err != nil {
			t.Fatal(err)
		}
		// The first leg is virtual, the second is not.
		if parent.IsVirtual != virtual || parent.Counting.Excluded("heatmap") != virtual {
			t.Fatalf("after adding a leg with virtual=%v: parent virtual/excluded = %v/%v", virtual, parent.IsVirtual, parent.Counting.Excluded("heatmap"))
		}
	}
}
