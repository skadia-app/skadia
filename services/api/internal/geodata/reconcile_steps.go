package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// mapPass runs the removal and the map-data steps of an area (all steps
// before the grid steps). An area that ends here is finalized: a failed
// removal, a deleted area, a plan that failed or does not fit the disk, and
// an area without grid work in this pass (gridPassDue). The others are
// marked waiting (workingWaiting) and return outcomeWaiting. A stop from
// outside returns at once (the caller records it).
func (r *Reconciler) mapPass(ctx context.Context, rep tasks.Reporter, run *areaRun) (areaOutcome, error) {
	if run.work.HasOp(OpDelete) || run.work.HasOp(OpRemoveOSM) {
		if err := r.removal(ctx, rep, run); err != nil || ctx.Err() != nil {
			return outcomeStopped, err
		}
		if run.failure != nil {
			return r.finalize(ctx, run)
		}
		if run.work.HasOp(OpDelete) {
			return r.deleteArea(ctx, run)
		}
	}

	if r.cfg.DiskPlanner != nil && !run.ignoreDisk {
		if err := run.planErr; err != nil {
			if ctx.Err() != nil {
				return outcomeStopped, nil
			}
			run.fail("", &StepError{Code: CodeStepFailed, Message: "plan: " + err.Error()})
			return r.finalize(ctx, run)
		}
		if check := r.cfg.CheckDisk(ctx, run.plan.DiskNeed()); !check.OK {
			run.fail("", insufficientDisk(check))
			return r.finalize(ctx, run)
		}
	}

	if out, ended, err := r.runSteps(ctx, rep, run, passSteps(false)); ended {
		return out, err
	}
	if !run.gridPassDue() {
		return r.finalize(ctx, run)
	}
	if err := r.recordErr(ctx, r.setWorkingStep(ctx, run, workingWaiting)); err != nil {
		return outcomeFailed, err
	}
	if ctx.Err() != nil {
		return outcomeStopped, nil
	}
	return outcomeWaiting, nil
}

// gridPass runs the grid steps of an area that waited for them and
// finalizes it. A stop from outside returns at once (the caller records it).
func (r *Reconciler) gridPass(ctx context.Context, rep tasks.Reporter, run *areaRun) (areaOutcome, error) {
	if err := r.recordErr(ctx, r.setWorkingStep(ctx, run, "")); err != nil {
		return outcomeFailed, err
	}
	if out, ended, err := r.runSteps(ctx, rep, run, passSteps(true)); ended {
		return out, err
	}
	return r.finalize(ctx, run)
}

// gridPassDue reports whether a grid step may have work for the area in this
// attempt: the pass builds derived data (derivedPass), and a grid step of a
// feature of the area is neither done nor skipped because a prerequisite
// failed. Whether its cells need a build is decided in the grid pass, after
// the map-data steps of all areas of the run.
func (run *areaRun) gridPassDue() bool {
	if !derivedPass(run.work, run.area, run.policy) {
		return false
	}
	for _, step := range passSteps(true) {
		if run.attempt.IsDone(string(step)) || run.prerequisiteBroken(step) {
			continue
		}
		for _, f := range run.area.Features {
			if kind, ok := f.CellKind(); ok && slices.Contains(step.CellKinds(), kind) {
				return true
			}
		}
	}
	return false
}

// runSteps runs steps of the area in order, each when it has work and, with
// the disk checks on, when its estimate fits the disk. ended reports that the
// area cannot go on (a stop from outside, or an error recording it); out and
// err are then the result of the pass.
func (r *Reconciler) runSteps(ctx context.Context, rep tasks.Reporter, run *areaRun, steps []StepID) (out areaOutcome, ended bool, err error) {
	checkDisk := r.cfg.DiskPlanner != nil && !run.ignoreDisk
	for _, step := range steps {
		if ctx.Err() != nil {
			return outcomeStopped, true, nil
		}
		if run.prerequisiteBroken(step) {
			run.broken[step] = true
			continue
		}
		state, err := r.workState(ctx, run, step)
		if err != nil {
			if ctx.Err() != nil {
				return outcomeStopped, true, nil
			}
			return outcomeFailed, true, err
		}
		if !HasWork(step, state) {
			continue
		}
		// A step the estimate did not foresee gets no check of its own.
		if ps, ok := run.plan.Step(step); ok && checkDisk && !emptyNeed(ps.DiskNeed()) {
			if check := r.cfg.CheckDisk(ctx, ps.DiskNeed()); !check.OK {
				run.fail(step, insufficientDisk(check))
				continue
			}
		}
		if err := r.execute(ctx, rep, run, step); err != nil || ctx.Err() != nil {
			return outcomeStopped, true, err
		}
	}
	if ctx.Err() != nil {
		return outcomeStopped, true, nil
	}
	return outcomeSkipped, false, nil
}

// removal runs the removal steps with the disk guard paused. After both
// succeeded for a remove_osm op the area's OSM bookkeeping is reset.
func (r *Reconciler) removal(ctx context.Context, rep tasks.Reporter, run *areaRun) error {
	rep.PauseDiskGuard(true)
	defer rep.PauseDiskGuard(false)
	for _, step := range RemovalSteps {
		if ctx.Err() != nil {
			return nil
		}
		if run.prerequisiteBroken(step) {
			run.broken[step] = true
			continue
		}
		if !HasWork(step, WorkState{Area: run.area, Work: run.work, Attempt: run.attempt}) {
			continue
		}
		if err := r.execute(ctx, rep, run, step); err != nil || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

func emptyNeed(n tasks.DiskNeed) bool {
	if n.DatabasePersistent > 0 || n.DatabaseTransient > 0 {
		return false
	}
	for _, v := range n.Volumes {
		if v.Persistent > 0 || v.Transient > 0 {
			return false
		}
	}
	return true
}

func insufficientDisk(check tasks.DiskCheck) *StepError {
	params := map[string]any{"missing": check.Missing}
	if len(check.Errors) > 0 {
		params["errors"] = check.Errors
	}
	return &StepError{Code: CodeInsufficientDisk, Params: params}
}

// prerequisiteBroken reports whether a step this one depends on failed in
// this pass.
func (run *areaRun) prerequisiteBroken(step StepID) bool {
	for _, p := range stepPrerequisites[step] {
		if run.broken[p] {
			return true
		}
	}
	return false
}

// fail records a failing step; the first failure is the one stored.
func (run *areaRun) fail(step StepID, err error) {
	if step != "" {
		run.broken[step] = true
	}
	if run.failure != nil {
		return
	}
	info := errorInfo(step, err)
	run.failure = &info
}

func errorInfo(step StepID, err error) ErrorInfo {
	now := time.Now().UTC()
	info := ErrorInfo{Code: CodeStepFailed, Step: string(step), At: &now}
	if se, ok := errors.AsType[*StepError](err); ok {
		info.Code, info.Params, info.Message = se.Code, se.Params, se.Message
		if info.Message == "" && se.Err != nil {
			info.Message = se.Err.Error()
		}
	} else if err != nil {
		info.Message = err.Error()
	}
	if len(info.Message) > 2000 {
		info.Message = info.Message[:2000]
	}
	return info
}

// workState reads what the has-work rules of step need: the cells of a
// grid step's kind are read (missing, failed, outdated) only for that step.
func (r *Reconciler) workState(ctx context.Context, run *areaRun, step StepID) (WorkState, error) {
	s := WorkState{Area: run.area, Work: run.work, Attempt: run.attempt, Policy: run.policy}
	a := run.area
	if len(a.SourceIDs) > 0 {
		src, err := ListSources(ctx, r.cfg.DB, a.SourceIDs)
		if err != nil {
			return s, err
		}
		s.Sources = src
	}
	if a.HasFeature(FeatureOSMData) {
		var cats []string
		err := r.cfg.DB.QueryRow(ctx, `SELECT categories FROM osm_import_regions WHERE region_id = $1`, a.ID).Scan(&cats)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return s, fmt.Errorf("import record of area %s: %w", a.ID, err)
		default:
			if cats == nil {
				cats = []string{}
			}
			s.ImportedCategories = cats
		}
	}
	status, err := r.stepCellStatus(ctx, run, step)
	if err != nil {
		return s, err
	}
	s.SetCells(status)
	return s, nil
}

// stepCellStatus returns the missing, failed and outdated cells of the grid
// kinds step writes, for the area's features (none for other steps). The
// input versions are computed over all areas as they stand, the area itself
// as the run sees it (generations of earlier steps).
func (r *Reconciler) stepCellStatus(ctx context.Context, run *areaRun, step StepID) (map[CellKind]CellStatus, error) {
	a := run.area
	var kinds []CellKind
	for _, f := range a.Features {
		if kind, ok := f.CellKind(); ok && slices.Contains(step.CellKinds(), kind) {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 {
		return nil, nil
	}
	areas, err := ListAreas(ctx, r.cfg.DB)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(areas, func(x Area) bool { return x.ID == a.ID }); i >= 0 {
		areas[i] = a
	}
	env := run.policy.VersionEnv(run.versions)
	out := make(map[CellKind]CellStatus, len(kinds))
	for _, kind := range kinds {
		st, err := CellsToBuild(ctx, r.cfg.DB, env, kind, CellIDsFor(kind, a.BBox), areas)
		if err != nil {
			return nil, fmt.Errorf("cells of area %s: %w", a.ID, err)
		}
		out[kind] = st
	}
	return out, nil
}

// execute runs one step and records its outcome. It returns an error only
// when the outcome could not be recorded (errAreaLost or a database error
// on a context that is still alive).
func (r *Reconciler) execute(ctx context.Context, rep tasks.Reporter, run *areaRun, step StepID) error {
	// The start comes from this worker's clock: the builders compare it with
	// the modification times of the files they write (KeepNewerThan).
	run.attempt.stepBegins(step, time.Now().UTC())
	run.step = &step
	if err := r.saveAttempt(ctx, run); err != nil {
		return r.recordErr(ctx, err)
	}
	rep.SetPhase(string(step))
	run.kinds = append(run.kinds, step.CellKinds()...)

	started := time.Now()
	in := StepInput{
		JobID: run.jobID, Area: run.area, Work: run.work, Attempt: cloneAttempt(run.attempt),
		Reporter: rep, IgnoreDisk: run.ignoreDisk, Policy: run.policy,
	}
	if step == StepOSMImport {
		in.RecordRead = r.readRecorder(ctx, run)
	}
	res, stepErr := r.cfg.Steps.RunStep(ctx, step, in)
	elapsed := time.Since(started)
	run.wrote = run.wrote || res.Wrote
	if res.Wrote && run.runWrote != nil {
		for _, k := range step.CellKinds() {
			run.runWrote[k] = true
		}
	}
	if res.OSMChanged {
		run.osmChanged = true
		run.attempt.OSMChanged = true
	} else if step == StepOSMRemove && res.Wrote {
		// The rows are gone: a change an earlier attempt still had to report
		// has nothing left to read.
		run.attempt.OSMChanged = false
	}
	if res.CellsAdded > 0 {
		run.attempt.DEMAdded = true
	}
	if stepErr != nil {
		if ctx.Err() != nil {
			// Stopped from outside: recorded by the caller.
			return nil
		}
		slog.Warn("geodata: step failed", "area", run.area.ID, "step", step, "error", stepErr)
		run.fail(step, stepErr)
		return nil
	}
	if res.NoWork {
		delete(run.attempt.StepStarted, string(step))
		if len(run.attempt.StepStarted) == 0 {
			run.attempt.StepStarted = nil
		}
		// The step did nothing: it is no longer the area's working step.
		run.step = nil
		return r.recordErr(ctx, r.saveAttempt(ctx, run))
	}
	stats := res.Stats
	if stats.Seconds == 0 {
		stats.Seconds = elapsed.Seconds()
	}
	// The work of the step is done: its bookkeeping is written also when the
	// run is being stopped, so that the attempt never lists a step whose
	// results the area does not record.
	beforeAttempt, beforeArea := cloneAttempt(run.attempt), run.area
	if step == StepOSMImport {
		run.attempt.NoData = res.NoData
	}
	run.attempt.stepDone(step, stats)
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := r.recordStep(rctx, run, step); err != nil {
		run.attempt, run.area = beforeAttempt, beforeArea
		run.step = &step
		return err
	}
	return nil
}
