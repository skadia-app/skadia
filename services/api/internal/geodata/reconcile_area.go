package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// workingWaiting is the working_step of an area whose map-data steps are
// done and whose grid steps wait for the map-data steps of the run's other
// areas (Reconciler.Run). The run still holds the area; a run that ends
// without getting to the grid pass leaves it to the next run, also when the
// worker died: ReleaseStaleAreas releases such an area without marking it
// interrupted, as no step of it was running.
const workingWaiting = "waiting"

// areaRun is the state of the work on one area within a run.
type areaRun struct {
	jobID      string
	area       Area
	work       Work
	attempt    Attempt
	manualAt   *time.Time
	ignoreDisk bool
	limit      time.Duration
	unitStart  time.Time // when the area's clock started (Reporter.BeginUnit with limit)
	plan       AreaPlan  // estimate when the area started
	planErr    error     // planning failed: the area fails unless the disk check is overridden
	prevCode   string    // last_error code when the area started
	step       *StepID
	wrote      bool
	failure    *ErrorInfo
	broken     map[StepID]bool   // failed, or skipped because a prerequisite failed
	kinds      []CellKind        // grid kinds of the steps executed in this pass
	runWrote   map[CellKind]bool // grid kinds written in this run (shared by its areas; nil: not tracked)
	osmChanged bool              // a step of this run changed the area's OSM rows
	handedOn   bool              // released for a later run with its attempt (and its OSM change) written
	policy     Policy            // derived data policy of the run
	versions   VersionEnv        // version environment of the run (Snapshot)
}

// errAreaLost reports that the area is no longer marked as applied by this
// run (another worker took over after this one lost its lease).
var errAreaLost = errors.New("geodata: the area is no longer applied by this run")

// claimArea locks the area, checks it is still eligible and not left for
// the window, captures the work and marks the area as applied by jobID.
func (r *Reconciler) claimArea(ctx context.Context, jobID, id string, windowOpen bool) (*areaRun, areaOutcome, error) {
	var run *areaRun
	out := outcomeSkipped
	err := pgx.BeginFunc(ctx, r.cfg.DB, func(tx pgx.Tx) error {
		a, err := GetAreaForUpdate(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := reconcileNow(ctx, tx)
		if err != nil {
			return err
		}
		if !Eligible(a, now) {
			return nil
		}
		if a.WorkingJobID != nil && *a.WorkingJobID != jobID {
			if working, err := AreaWorking(ctx, tx, a); err != nil || working {
				return err
			}
		}
		if !windowOpen && a.ManualRequestedAt == nil {
			out = outcomeWindowWait
			return nil
		}
		w := Work{Rev: a.DesiredRev, RefreshAt: a.RefreshRequestedAt, Ops: SortOps(a.RequestedOps)}
		attempt, continued := continueOrBegin(a.Attempt, w)
		raw, err := marshalJSON(attempt, "{}")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE geo_areas SET working_job_id = $2::uuid, working_step = NULL, attempt = $3, updated_at = now()
			 WHERE id = $1`, id, jobID, raw); err != nil {
			return fmt.Errorf("mark area %s: %w", id, err)
		}
		a.WorkingJobID, a.WorkingStep, a.Attempt = &jobID, nil, attempt
		run = &areaRun{
			jobID: jobID, area: a, work: w, attempt: attempt, manualAt: a.ManualRequestedAt,
			ignoreDisk: a.ManualIgnoreDisk, broken: map[StepID]bool{},
		}
		if a.LastError != nil {
			run.prevCode = a.LastError.Code
		}
		slog.Info("geodata: applying area", "area", id, "rev", w.Rev, "ops", w.Ops,
			"refresh", w.RefreshAt != nil, "continued", continued, "manual", a.ManualRequestedAt != nil)
		return nil
	})
	return run, out, err
}

// startArea claims an area and runs its map-data pass (mapPass). An area
// whose grid steps wait for the map-data steps of the run's other areas ends
// with outcomeWaiting: the run still holds it and finishArea finishes it. It
// returns the run of the area when the area was claimed, and an error only
// for failures that stop the run (database errors outside an area's steps, a
// lost area).
func (r *Reconciler) startArea(ctx context.Context, rc tasks.RunContext, rep tasks.Reporter, id string,
	policy Policy, versions VersionEnv, wrote map[CellKind]bool) (areaOutcome, *areaRun, error) {
	run, out, err := r.claimArea(ctx, rc.JobID, id, r.cfg.WindowOpen())
	if err != nil {
		if ctx.Err() != nil {
			return outcomeStopped, nil, nil
		}
		return outcomeSkipped, nil, err
	}
	if run == nil {
		if out == outcomeWindowWait {
			slog.Info("geodata: maintenance window closed, area left for the next opening", "area", id)
		}
		return out, nil, nil
	}
	run.runWrote = wrote
	run.policy, run.versions = policy, versions

	// The estimate is computed once: it bounds the area in time and, after
	// the removal steps, is checked against the disk. It is decided on the
	// attempt as it stands; the removal steps it contains carry no need.
	// Planning (size and replication probes) already runs on the area's own
	// clock, with the lower bound of its limit; the limit from the estimate
	// replaces it once the estimate is known.
	run.plan = AreaPlan{ID: id}
	run.limit = 0
	if r.cfg.TimeLimiter != nil {
		run.limit = r.cfg.TimeLimiter.TimeLimit(run.plan)
	}
	run.beginUnit(rep, run.limit)
	if r.cfg.DiskPlanner != nil {
		if p, err := r.cfg.DiskPlanner.DiskPlan(ctx, run.area); err != nil {
			run.planErr = err
		} else {
			run.plan = p
		}
		if r.cfg.TimeLimiter != nil {
			run.limit = r.cfg.TimeLimiter.TimeLimit(run.plan)
		}
		run.beginUnit(rep, run.limit)
	}

	out, err = r.mapPass(ctx, rep, run)
	out, err = r.settle(ctx, run, out, err)
	return out, run, err
}

// finishArea runs the grid pass of an area that waited for it (gridPass) on
// what is left of the area's time limit, and finalizes the area. Its error,
// as startArea's, stops the run.
func (r *Reconciler) finishArea(ctx context.Context, rep tasks.Reporter, run *areaRun) (areaOutcome, error) {
	rep.BeginUnit(run.area.ID, run.remainingLimit(time.Now()))
	out, err := r.gridPass(ctx, rep, run)
	return r.settle(ctx, run, out, err)
}

// beginUnit starts the area's clock with limit.
func (run *areaRun) beginUnit(rep tasks.Reporter, limit time.Duration) {
	rep.BeginUnit(run.area.ID, limit)
	run.unitStart = time.Now()
}

// remainingLimit returns the limit of the area's grid pass: what is left at
// now of the limit its clock started with, so that both passes together stay
// within it. No limit (tasks.NoLimit) stays none; the task's MaxRuntime (0)
// applies to the grid pass anew, as its remainder is not known here. A limit
// used up returns the smallest one, which the engine's next check ends.
func (run *areaRun) remainingLimit(now time.Time) time.Duration {
	if run.limit <= 0 {
		return run.limit
	}
	return max(run.limit-now.Sub(run.unitStart), time.Nanosecond)
}

// settle ends a pass of an area: a lost area stops the run; a stop from
// outside is recorded (recordStop); a database error while recording the
// area fails the area and the run goes on. Otherwise out stands.
func (r *Reconciler) settle(ctx context.Context, run *areaRun, out areaOutcome, err error) (areaOutcome, error) {
	if errors.Is(err, errAreaLost) {
		slog.Warn("geodata: area taken over by another run", "area", run.area.ID)
		return outcomeStopped, err
	}
	if ctx.Err() != nil {
		return r.recordStop(ctx, run), nil
	}
	if err != nil {
		// A database error while recording the area: it fails with the
		// error, the run goes on with the next area.
		step := StepID("")
		if run.step != nil {
			step = *run.step
		}
		run.failure = nil
		run.fail(step, err)
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		if rerr := r.recordFailure(rctx, run, *run.failure); rerr != nil {
			return outcomeFailed, errors.Join(err, rerr)
		}
		r.bumpVersion(rctx, run.wrote)
		return outcomeFailed, nil
	}
	return out, nil
}

// releaseWaiting releases the areas that waited for the grid pass when the
// run does not get to it (a stop from outside, a failure that stops the
// run). An area whose map-data steps failed records that failure; the others
// keep their attempt and their manual marker, without an error, and continue
// with their grid steps in a later run, like areas not started yet. After a
// lost ownership nothing is written (the next run start releases them).
func (r *Reconciler) releaseWaiting(ctx context.Context, runs []*areaRun) {
	if len(runs) == 0 {
		return
	}
	if errors.Is(context.Cause(ctx), tasks.ErrCauseOwnershipLost) {
		slog.Warn("geodata: run lost its ownership before the grid steps of its areas", "areas", len(runs))
		return
	}
	for _, run := range runs {
		r.releaseWaitingArea(ctx, run)
	}
}

func (r *Reconciler) releaseWaitingArea(ctx context.Context, run *areaRun) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	var err error
	if run.failure != nil {
		err = r.recordFailure(rctx, run, *run.failure)
	} else if err = r.releaseArea(rctx, run); err == nil {
		slog.Info("geodata: area left before its grid steps; a later run continues it", "area", run.area.ID)
	}
	if err != nil {
		slog.Warn("geodata: releasing an area before its grid steps failed; the next run start releases it",
			"area", run.area.ID, "error", err)
	}
	r.bumpVersion(rctx, run.wrote)
}

// releaseArea ends the run's hold on the area without recording an outcome:
// the attempt is written, the manual marker stays. The area is then handed
// on: its attempt carries its OSM change to the run that applies it.
func (r *Reconciler) releaseArea(ctx context.Context, run *areaRun) error {
	attempt, err := marshalJSON(run.attempt, "{}")
	if err != nil {
		return err
	}
	tag, err := r.cfg.DB.Exec(ctx, `
		UPDATE geo_areas SET attempt = $3, working_job_id = NULL, working_step = NULL, updated_at = now()
		 WHERE id = $1 AND working_job_id = $2::uuid`, run.area.ID, run.jobID, attempt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errAreaLost
	}
	run.handedOn = true
	return nil
}

// deleteArea removes the area row after its removal steps succeeded.
func (r *Reconciler) deleteArea(ctx context.Context, run *areaRun) (areaOutcome, error) {
	tag, err := r.cfg.DB.Exec(ctx, `DELETE FROM geo_areas WHERE id = $1 AND working_job_id = $2::uuid`, run.area.ID, run.jobID)
	if err != nil {
		if ctx.Err() != nil {
			return outcomeStopped, nil
		}
		return outcomeFailed, fmt.Errorf("delete area %s: %w", run.area.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return outcomeStopped, errAreaLost
	}
	slog.Info("geodata: area deleted", "area", run.area.ID)
	r.bumpVersion(ctx, true)
	return outcomeApplied, nil
}
