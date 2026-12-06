package handler

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestSortActiveJobs_RunningAlwaysFirst(t *testing.T) {
	now := time.Now().UTC()
	finRecent := now.Add(-5 * time.Second)
	finOlder := now.Add(-60 * time.Second)

	jobs := []database.BackgroundJob{
		{ID: "completed-new", Status: "completed", StartedAt: now.Add(-10 * time.Second), FinishedAt: &finRecent},
		{ID: "failed-old", Status: "failed", StartedAt: now.Add(-2 * time.Minute), FinishedAt: &finOlder},
		{ID: "running-old", Status: "running", StartedAt: now.Add(-20 * time.Minute)},
		{ID: "running-new", Status: "running", StartedAt: now.Add(-1 * time.Minute)},
	}

	sortActiveJobs(jobs)

	want := []string{"running-new", "running-old", "completed-new", "failed-old"}
	for i, id := range want {
		if jobs[i].ID != id {
			t.Fatalf("jobs[%d].ID = %q, want %q (full order: %+v)", i, jobs[i].ID, id, jobs)
		}
	}
}
