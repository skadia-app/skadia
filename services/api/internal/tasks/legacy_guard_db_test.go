package tasks

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Only the engine ends a run row: the legacy completion functions of the
// job pipelines leave a row with a task key running, so a reused pipeline
// cannot end a run past the schedule update.
func TestEngine_OnlyTheEngineEndsARunRow(t *testing.T) {
	env := newEngineTestEnv(t)
	db := &database.DB{Pool: env.pool}
	statusDuringRun := make(chan string, 1)
	var def *Definition
	def = env.register("legacyend", func(ctx context.Context, rc RunContext) error {
		var entity string
		_ = env.pool.QueryRow(ctx, `UPDATE background_jobs SET entity_id = id::text WHERE id = $1::uuid RETURNING entity_id`, rc.JobID).Scan(&entity)
		calls := []func() error{
			func() error { return db.CompleteBackgroundJob(ctx, rc.JobID, false, "") },
			func() error { return db.CompleteBackgroundJob(ctx, rc.JobID, true, "boom") },
			func() error {
				return db.CompleteBackgroundJobWithOptions(ctx, rc.JobID, true, "boom", database.CompleteJobOptions{})
			},
			func() error { return db.FailBackgroundJob(ctx, rc.JobID) },
			func() error { return db.CancelRunningJobsForEntity(ctx, rc.UserID, entity) },
			func() error { db.CompleteBackgroundJobByType(ctx, def.JobType, rc.UserID); return nil },
		}
		for i, call := range calls {
			if err := call(); err != nil {
				t.Errorf("legacy call %d: %v", i, err)
			}
		}
		var st string
		_ = env.pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1::uuid`, rc.JobID).Scan(&st)
		statusDuringRun <- st
		return nil
	})
	id := env.insertSchedule(def.Key, Timing{}, dueNow())
	a := env.engine("a")
	a.claimPass(context.Background())
	if st := <-statusDuringRun; st != "running" {
		t.Fatalf("a legacy function ended the run row: status %q", st)
	}
	waitFor(t, "engine completion", func() bool { r := env.runs(id); return len(r) == 1 && r[0].status == "completed" })
	if r := env.runs(id); r[0].err != nil {
		t.Fatalf("run error = %v", *r[0].err)
	}
	if s := env.schedule(id); s.LastStatus == nil || *s.LastStatus != "completed" || s.NextRunAt == nil {
		t.Fatalf("schedule = %+v", s)
	}
}
