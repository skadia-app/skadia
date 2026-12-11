package tasks

import (
	"context"
	"testing"
)

// A completion and a concurrent deletion of the run's schedule take their
// locks in the same order: the deletion, which holds the schedule lock
// first, goes through while the completion waits, and the completion then
// ends the run without the deleted schedule. Neither fails with a deadlock.
func TestEngine_CompletionAndScheduleDeletionDoNotDeadlock(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("cmpdel", noop)
	id := env.insertSchedule(def.Key, Timing{}, nil)
	a := env.engine("a")
	jobID := env.insertEngineRun(a.WorkerID(), def.Key, id)

	// The deleting transaction has locked the schedule, as DELETE does
	// before it reaches the referencing run rows.
	h := env.beginHolder()
	h.exec(t, `SELECT 1 FROM task_schedules WHERE id = $1::uuid FOR UPDATE`, id)
	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := a.completeRun(context.Background(), completion{jobID: jobID, expectedWorker: a.WorkerID(), out: outcome{kind: outcomeSuccess}})
		done <- result{ok, err}
	}()
	env.waitBlockedBy(h.pid)
	if _, err := h.Exec(context.Background(), `DELETE FROM task_schedules WHERE id = $1::uuid`, id); err != nil {
		t.Fatalf("deleting the schedule: %v", err)
	}
	if err := h.Commit(context.Background()); err != nil {
		t.Fatalf("committing the deletion: %v", err)
	}
	r := <-done
	if r.err != nil || !r.ok {
		t.Fatalf("completion = %v %v, want ended", r.ok, r.err)
	}
	if st, _, _ := env.jobStatus(jobID); st != "completed" {
		t.Fatalf("run = %s, want completed", st)
	}
}
