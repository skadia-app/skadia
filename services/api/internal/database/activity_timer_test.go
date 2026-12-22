package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityTimerStorage(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	ctx := t.Context()
	start := time.Date(2032, 3, 1, 1, 0, 0, 0, time.UTC)
	data := &model.ActivityData{StartedAt: start, EndedAt: start.Add(time.Hour), ElapsedTimeS: 3600, SportType: "running", TimerTimeS: new(0)}
	a, err := db.InsertActivity(ctx, user, data)
	if err != nil {
		t.Fatal(err)
	}
	for _, timer := range []*int{new(0), nil, new(30)} {
		if timer == nil || *timer != 0 {
			data.TimerTimeS = timer
			if err := db.UpdateActivityParserMetrics(ctx, a.ID, data); err != nil {
				t.Fatal(err)
			}
		}
		detail, err := db.GetActivity(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		page, err := db.ListActivities(ctx, user, "", 5, "elapsed_time_s", "desc", model.ActivityFilters{})
		if err != nil || len(page.Activities) != 1 {
			t.Fatalf("list: %v %v", page, err)
		}
		for _, got := range []*int{detail.TimerTimeS, page.Activities[0].TimerTimeS} {
			if (got == nil) != (timer == nil) || got != nil && *got != *timer {
				t.Fatalf("timer=%v, want %v", got, timer)
			}
		}
	}
}
