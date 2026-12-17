package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ReconcileKey is the task key and built-in schedule key of
// geodata.reconcile.
const ReconcileKey = "geodata.reconcile"

// retryDelay is how long an area that failed waits for its next automatic
// attempt.
const retryDelay = 24 * time.Hour

// recordTimeout bounds the statements that record an area after its run was
// stopped (they run on a context that is not cancelled).
const recordTimeout = 10 * time.Second

// Reconciler applies areas: the run of geodata.reconcile.
type Reconciler struct {
	cfg ReconcileConfig
}

// Run applies all eligible areas (geodata.reconcile) in two passes: first
// the removals and map-data steps of every area, one area after another,
// then the grid steps (segments, coverage, routing tiles) of those areas,
// again one after another. The grid steps thus see the imports of all areas
// of the run, and a cell shared by several of them is built once.
// When it ends with an ordinary error it sets the failure message
// (failureMessage) or, for a failure without a message key, removes an
// earlier message; a stopped run is left to the engine's code.
func (r *Reconciler) Run(ctx context.Context, rc tasks.RunContext) error {
	rep := rc.Reporter
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	err := r.run(ctx, rc, rep)
	if err != nil && ctx.Err() == nil {
		if _, skipped := errors.AsType[*tasks.SkippedError](err); !skipped {
			rep.SetMessage(failureMessage(err))
		}
	}
	return err
}

func (r *Reconciler) run(ctx context.Context, rc tasks.RunContext, rep tasks.Reporter) error {
	db := r.cfg.DB
	started := time.Now()
	if n, err := ReleaseStaleAreas(ctx, db); err != nil {
		return err
	} else if n > 0 {
		slog.Info("geodata: released areas of ended runs", "areas", n)
		// The ended run may have changed tables or files before it stopped
		// without bumping (killed, lost its ownership, outlived the
		// shutdown grace): every instance reloads its readers.
		r.bumpVersion(ctx, true)
	}
	if p, ok := r.cfg.Steps.(RunPreparer); ok {
		p.PrepareRun(ctx, started)
	}
	if r.cfg.RefreshSourceURLs != nil {
		if n, err := r.cfg.RefreshSourceURLs(ctx, db); err != nil {
			slog.Warn("geodata: refreshing the source URLs from the catalogue failed", "error", err)
		} else if n > 0 {
			slog.Info("geodata: source URLs refreshed from the catalogue", "sources", n)
		}
	}
	if r.cfg.InventoryPass != nil {
		if _, err := r.cfg.InventoryPass.Run(ctx); err != nil {
			slog.Warn("geodata: inventory pass failed", "error", err)
		}
	}
	policy := r.cfg.Policy()
	// The builder files (profiles, jar) are read once per run.
	versions := r.cfg.Versions.Snapshot()
	areas, err := ListAreas(ctx, db)
	if err != nil {
		return err
	}
	now, err := reconcileNow(ctx, db)
	if err != nil {
		return err
	}
	var queue []Area
	for _, a := range areas {
		if Eligible(a, now) {
			queue = append(queue, a)
		}
	}
	orderAreas(queue)
	rep.SetTotal(int64(len(queue)))

	attempted := map[string]Work{}
	wrote := map[CellKind]bool{}
	changes := &osmChanges{}
	failed, applied, ended := 0, 0, 0
	var (
		runErr  error
		waiting []*areaRun // areas whose grid steps wait for the grid pass, in queue order
	)
	// The steps report their own progress through the same counters:
	// restore the count of the areas the run ended.
	progress := func() {
		rep.SetTotal(int64(len(queue)))
		rep.SetProgress(int64(ended))
	}
	endArea := func(run *areaRun, out areaOutcome) {
		if run != nil {
			attempted[run.area.ID] = run.work
		}
		changes.areaEnded(run, out == outcomeApplied)
		switch out {
		case outcomeApplied:
			applied++
		case outcomeFailed:
			failed++
		}
		ended++
		progress()
	}

	// Map-data pass: removals and the map-data steps of every area. An area
	// without grid work ends here; the others wait, still held by the run.
	for _, a := range queue {
		if ctx.Err() != nil {
			break
		}
		out, run, err := r.startArea(ctx, rc, rep, a.ID, policy, versions, wrote)
		if out == outcomeWaiting {
			waiting = append(waiting, run)
			progress()
		} else {
			endArea(run, out)
		}
		if err != nil {
			runErr = err
			break
		}
		if out == outcomeStopped {
			break
		}
	}
	// Grid pass: the grid steps of the waiting areas, each on what is left
	// of its time limit, then their finalize. It does not depend on the
	// maintenance window: the run finishes the areas it started.
	for len(waiting) > 0 && runErr == nil && ctx.Err() == nil {
		run := waiting[0]
		waiting = waiting[1:]
		out, err := r.finishArea(ctx, rep, run)
		endArea(run, out)
		if err != nil {
			runErr = err
			break
		}
		if out == outcomeStopped {
			break
		}
	}
	// Areas the grid pass did not get to (a stop, a failure that stops the
	// run) are released and continue in a later run.
	r.releaseWaiting(ctx, waiting)
	for _, run := range waiting {
		changes.areaEnded(run, false)
	}
	// The change is reported once, after the grid pass: the routing tiles
	// and coverage of the changed areas are rebuilt by then, so what the
	// event triggers reads the new data. It is reported also after a
	// failure or a stop, for the areas the run ended (osmChanges.areaEnded);
	// an area released for a later run is reported by the run that applies
	// it. The run phases (landmarks) do not change what the event's
	// consumers read.
	r.emitChanged(ctx, changes)

	var phaseErr error
	if runErr == nil && ctx.Err() == nil {
		pr := &phaseRun{
			automatic:   !rc.AdminRequested(),
			windowOpen:  r.cfg.WindowOpen(),
			forcedTiles: wrote[KindRoutingTile] && forcedTileRebuild(queue, attempted),
		}
		phaseErr = r.runPhases(ctx, rep, wrote, pr)
	}

	stopCause := error(nil)
	if ctx.Err() != nil {
		stopCause = context.Cause(ctx)
		if stopCause == nil {
			stopCause = ctx.Err()
		}
	}
	// Areas left behind get a further run: those the window kept back, those
	// an admin changed during the run, those a timed-out area kept from
	// starting. A cancelled run, the disk guard and a lost or stopping worker
	// request nothing.
	if runErr == nil && (stopCause == nil || errors.Is(stopCause, tasks.ErrCauseTimeout)) {
		r.requestForLeftovers(ctx, attempted)
	}
	r.notifyRequestedAreas(ctx)
	switch {
	case runErr != nil:
		return runErr
	case stopCause != nil:
		return stopCause
	case failed > 0:
		return errors.Join(&areasFailedError{failed: failed, total: failed + applied}, phaseErr)
	}
	return phaseErr
}

// notifyRequestedAreas tells the requesters of approved area requests whose
// area finished its first run (NotifyRequestedAreasReady), also after a
// failed or stopped run: the areas it settled stay settled. It runs on a
// context that outlives the run's; a failure is logged and retried at the
// end of the next run, since the requests stay due. It also prunes old
// requests (pruneAreaRequests), so that they go also when nobody creates
// new ones.
func (r *Reconciler) notifyRequestedAreas(ctx context.Context) {
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := pruneAreaRequests(nctx, r.cfg.DB); err != nil {
		slog.Warn("geodata: pruning old area requests failed", "error", err)
	}
	n, err := NotifyRequestedAreasReady(nctx, r.cfg.DB, nil, r.cfg.FirstRunChecks...)
	if err != nil {
		slog.Warn("geodata: notifying requesters of finished areas failed", "error", err)
		return
	}
	if n > 0 {
		slog.Info("geodata: requesters told that their areas finished the first run", "requests", n)
	}
}

// requestForLeftovers requests a run when eligible areas remain that this
// run did not apply as they stand now: in manual mode when one of them
// carries the manual marker, so that it does not wait for the window.
func (r *Reconciler) requestForLeftovers(ctx context.Context, attempted map[string]Work) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	areas, err := ListAreas(rctx, r.cfg.DB)
	if err != nil {
		slog.Warn("geodata: reading areas for a follow-up run failed", "error", err)
		return
	}
	now, err := reconcileNow(rctx, r.cfg.DB)
	if err != nil {
		slog.Warn("geodata: reading areas for a follow-up run failed", "error", err)
		return
	}
	left, manual := 0, false
	for _, a := range areas {
		if !Eligible(a, now) {
			continue
		}
		if w, ok := attempted[a.ID]; ok && sameWork(w, Work{Rev: a.DesiredRev, RefreshAt: a.RefreshRequestedAt, Ops: a.RequestedOps}) {
			// Attempted on exactly this work (e.g. it did not fit the disk):
			// it waits for the next trigger.
			continue
		}
		left++
		manual = manual || a.ManualRequestedAt != nil
	}
	if left == 0 {
		return
	}
	mode := tasks.Automatic
	if manual {
		mode = tasks.Manual
	}
	slog.Info("geodata: areas left for a follow-up run", "areas", left, "manual", manual)
	if err := r.cfg.RequestRun(rctx, mode); err != nil {
		slog.Warn("geodata: follow-up run request failed", "error", err)
	}
}

func sameWork(a, b Work) bool {
	return a.Rev == b.Rev && equalTimePtr(a.RefreshAt, b.RefreshAt) && slices.Equal(SortOps(a.Ops), SortOps(b.Ops))
}

// setWorkingStep sets the working_step of an area the run holds (empty:
// none).
func (r *Reconciler) setWorkingStep(ctx context.Context, run *areaRun, step string) error {
	var arg *string
	if step != "" {
		arg = &step
	}
	tag, err := r.cfg.DB.Exec(ctx, `
		UPDATE geo_areas SET working_step = $3, updated_at = now()
		 WHERE id = $1 AND working_job_id = $2::uuid`, run.area.ID, run.jobID, arg)
	if err != nil {
		return fmt.Errorf("record working step of area %s: %w", run.area.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return errAreaLost
	}
	return nil
}

// recordErr drops a recording error caused by the run's own stop: the stop
// is recorded afterwards on a context that is not cancelled.
func (r *Reconciler) recordErr(ctx context.Context, err error) error {
	if err == nil || (ctx.Err() != nil && !errors.Is(err, errAreaLost)) {
		return nil
	}
	return err
}

// saveAttempt writes the attempt and the step in progress.
func (r *Reconciler) saveAttempt(ctx context.Context, run *areaRun) error {
	raw, err := marshalJSON(run.attempt, "{}")
	if err != nil {
		return err
	}
	var stepArg *string
	if run.step != nil {
		s := string(*run.step)
		stepArg = &s
	}
	tag, err := r.cfg.DB.Exec(ctx, `
		UPDATE geo_areas SET attempt = $3, working_step = $4, updated_at = now()
		 WHERE id = $1 AND working_job_id = $2::uuid`, run.area.ID, run.jobID, raw, stepArg)
	if err != nil {
		return fmt.Errorf("record attempt of area %s: %w", run.area.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return errAreaLost
	}
	return nil
}

// recordStep writes the bookkeeping of a step that succeeded together with
// the attempt, in one transaction.
func (r *Reconciler) recordStep(ctx context.Context, run *areaRun, step StepID) error {
	a := &run.area
	return pgx.BeginFunc(ctx, r.cfg.DB, func(tx pgx.Tx) error {
		switch step {
		case StepOSMImport:
			src, err := ListSources(ctx, tx, a.SourceIDs)
			if err != nil {
				return err
			}
			imported := map[string]ImportedSource{}
			var oldest *time.Time
			for _, s := range src {
				imported[s.ID] = ImportedSource{Sequence: s.Sequence, SourceTimestamp: s.SourceTimestamp}
				if s.SourceTimestamp != nil && (oldest == nil || s.SourceTimestamp.Before(*oldest)) {
					oldest = s.SourceTimestamp
				}
			}
			raw, err := marshalJSON(imported, "{}")
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `
				UPDATE geo_areas SET osm_generation = osm_generation + 1, osm_imported_sources = $3,
				       osm_source_timestamp = $4, updated_at = now()
				 WHERE id = $1 AND working_job_id = $2::uuid RETURNING osm_generation`,
				a.ID, run.jobID, raw, oldest).Scan(&a.OSMGeneration); err != nil {
				return lostOr(err, "record import of area %s", a.ID)
			}
			a.OSMImportedSources, a.OSMSourceTimestamp = imported, oldest
		case StepOSMEnrich:
			if err := tx.QueryRow(ctx, `
				UPDATE geo_areas SET enriched_generation = osm_generation, updated_at = now()
				 WHERE id = $1 AND working_job_id = $2::uuid RETURNING enriched_generation`,
				a.ID, run.jobID).Scan(&a.EnrichedGeneration); err != nil {
				return lostOr(err, "record enrichment of area %s", a.ID)
			}
		case StepCoverageBuild, StepRoutingTiles:
			f := FeatureCoverage
			if step == StepRoutingTiles {
				f = FeatureRoutingBadRouter
			}
			var gen int64
			if err := tx.QueryRow(ctx, `
				UPDATE geo_areas SET derived_generation = derived_generation || jsonb_build_object($3::text, osm_generation),
				       updated_at = now()
				 WHERE id = $1 AND working_job_id = $2::uuid RETURNING osm_generation`,
				a.ID, run.jobID, string(f)).Scan(&gen); err != nil {
				return lostOr(err, "record %s of area %s", step, a.ID)
			}
			derived := maps.Clone(a.DerivedGeneration)
			if derived == nil {
				derived = map[Feature]int64{}
			}
			derived[f] = gen
			a.DerivedGeneration = derived
		case StepSourceRemove:
			if run.work.HasOp(OpRemoveOSM) && !run.work.HasOp(OpDelete) {
				tag, err := tx.Exec(ctx, `
					UPDATE geo_areas SET osm_generation = 0, enriched_generation = 0, osm_imported_sources = '{}',
					       osm_source_timestamp = NULL, derived_generation = '{}', updated_at = now()
					 WHERE id = $1 AND working_job_id = $2::uuid`, a.ID, run.jobID)
				if err != nil {
					return fmt.Errorf("reset map data of area %s: %w", a.ID, err)
				}
				if tag.RowsAffected() == 0 {
					return errAreaLost
				}
				a.OSMGeneration, a.EnrichedGeneration = 0, 0
				a.OSMImportedSources, a.OSMSourceTimestamp, a.DerivedGeneration = map[string]ImportedSource{}, nil, map[Feature]int64{}
			}
		}
		run.step = nil
		raw, err := marshalJSON(run.attempt, "{}")
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE geo_areas SET attempt = $3, working_step = NULL, updated_at = now()
			 WHERE id = $1 AND working_job_id = $2::uuid`, a.ID, run.jobID, raw)
		if err != nil {
			return fmt.Errorf("record attempt of area %s: %w", a.ID, err)
		}
		if tag.RowsAffected() == 0 {
			return errAreaLost
		}
		return nil
	})
}

func lostOr(err error, format string, args ...any) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errAreaLost
	}
	return fmt.Errorf(format+": %w", append(args, err)...)
}

// finalize ends the work on an area that was not stopped from outside
// (§ step 8): the inventory scan of the kinds touched, then either the
// success bookkeeping or the failure, and in every case the release of the
// manual marker the attempt used.
func (r *Reconciler) finalize(ctx context.Context, run *areaRun) (areaOutcome, error) {
	a := run.area
	if r.cfg.Inventory != nil && len(run.kinds) > 0 {
		kinds := sortedCellKinds(run.kinds)
		if err := r.cfg.Inventory.ScanArea(ctx, a, kinds); err != nil {
			if ctx.Err() != nil {
				return outcomeStopped, nil
			}
			slog.Warn("geodata: inventory scan after the area failed", "area", a.ID, "error", err)
		}
	}
	if run.failure != nil {
		out := outcomeFailed
		if run.failure.Code == CodeInsufficientDisk && run.prevCode == CodeInsufficientDisk {
			out = outcomeNoRoom
		}
		if err := r.recordFailure(ctx, run, *run.failure); err != nil {
			if ctx.Err() != nil {
				return outcomeStopped, nil
			}
			return out, err
		}
		r.bumpVersion(ctx, run.wrote)
		return out, nil
	}

	var lastErr []byte
	if run.attempt.NoData {
		now := time.Now().UTC()
		var err error
		if lastErr, err = marshalJSON(ErrorInfo{Code: CodeNoData, Step: string(StepOSMImport), At: &now}, "null"); err != nil {
			return outcomeFailed, err
		}
	}
	// The figures of this attempt carry one marker, so that the last run
	// can be told apart from the steps that earlier runs left in the merged
	// last_run_stats.
	runAt := time.Now().UTC()
	marked := make(map[string]StepStats, len(run.attempt.Stats))
	for k, st := range run.attempt.Stats {
		st.RunAt = &runAt
		marked[k] = st
	}
	stats, err := marshalJSON(marked, "{}")
	if err != nil {
		return outcomeFailed, err
	}
	// The marker is released when it is the one the attempt captured, and
	// also when no work is pending any more: a marker without pending work
	// would lift the window and the disk check for a later refresh.
	tag, err := r.cfg.DB.Exec(ctx, `
		UPDATE geo_areas a
		   SET applied_rev = $3,
		       requested_ops = ARRAY(SELECT o FROM unnest(a.requested_ops) WITH ORDINALITY AS t(o, n)
		                              WHERE o <> ALL($4::text[]) ORDER BY n),
		       refresh_requested_at = CASE WHEN a.refresh_requested_at = $5 THEN NULL ELSE a.refresh_requested_at END,
		       last_error = $6::jsonb,
		       next_attempt_at = NULL,
		       attempt = '{}',
		       last_run_stats = a.last_run_stats || $7::jsonb,
		       manual_requested_at = CASE WHEN a.manual_requested_at IS NOT DISTINCT FROM $8 OR NOT (
		                                       a.desired_rev > $3 OR
		                                       (a.refresh_requested_at IS NOT NULL AND a.refresh_requested_at IS DISTINCT FROM $5))
		                                  THEN NULL ELSE a.manual_requested_at END,
		       manual_ignore_disk = CASE WHEN a.manual_requested_at IS NOT DISTINCT FROM $8 OR NOT (
		                                      a.desired_rev > $3 OR
		                                      (a.refresh_requested_at IS NOT NULL AND a.refresh_requested_at IS DISTINCT FROM $5))
		                                 THEN false ELSE a.manual_ignore_disk END,
		       working_job_id = NULL, working_step = NULL, updated_at = now()
		 WHERE a.id = $1 AND a.working_job_id = $2::uuid`,
		a.ID, run.jobID, run.work.Rev, opStrings(run.work.Ops), run.work.RefreshAt, lastErr, stats, run.manualAt)
	if err != nil {
		if ctx.Err() != nil {
			return outcomeStopped, nil
		}
		return outcomeFailed, fmt.Errorf("finalize area %s: %w", a.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return outcomeStopped, errAreaLost
	}
	slog.Info("geodata: area applied", "area", a.ID, "rev", run.work.Rev, "steps", run.attempt.Done)
	r.bumpVersion(ctx, run.wrote)
	return outcomeApplied, nil
}

// recordFailure stores a failure of the area: last_error, the next attempt
// (none for codes that need a decision and for insufficient_disk, which is
// checked again at every automatic attempt), the attempt (kept), and the
// release of the manual marker the attempt used.
func (r *Reconciler) recordFailure(ctx context.Context, run *areaRun, info ErrorInfo) error {
	raw, err := marshalJSON(info, "null")
	if err != nil {
		return err
	}
	attempt, err := marshalJSON(run.attempt, "{}")
	if err != nil {
		return err
	}
	retry := !NeedsDecision(info.Code) && info.Code != CodeInsufficientDisk
	tag, err := r.cfg.DB.Exec(ctx, `
		UPDATE geo_areas a
		   SET last_error = $3::jsonb,
		       next_attempt_at = CASE WHEN $4 THEN now() + make_interval(secs => $5) END,
		       attempt = $6,
		       manual_requested_at = CASE WHEN a.manual_requested_at IS NOT DISTINCT FROM $7 THEN NULL
		                                  ELSE a.manual_requested_at END,
		       manual_ignore_disk = CASE WHEN a.manual_requested_at IS NOT DISTINCT FROM $7 THEN false
		                                 ELSE a.manual_ignore_disk END,
		       working_job_id = NULL, working_step = NULL, updated_at = now()
		 WHERE a.id = $1 AND a.working_job_id = $2::uuid`,
		run.area.ID, run.jobID, raw, retry, retryDelay.Seconds(), attempt, run.manualAt)
	if err != nil {
		return fmt.Errorf("record failure of area %s: %w", run.area.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return errAreaLost
	}
	slog.Warn("geodata: area failed", "area", run.area.ID, "code", info.Code, "step", info.Step, "message", info.Message)
	return nil
}

// recordStop records an area whose run was stopped from outside, on a
// context that is not cancelled (§ stop-cause table).
func (r *Reconciler) recordStop(ctx context.Context, run *areaRun) areaOutcome {
	cause := context.Cause(ctx)
	if errors.Is(cause, tasks.ErrCauseOwnershipLost) {
		// The run row is no longer this worker's: nothing is written; the
		// next run start marks the area interrupted.
		slog.Warn("geodata: run lost its ownership while applying an area", "area", run.area.ID)
		return outcomeStopped
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	step := ""
	if run.step != nil {
		step = string(*run.step)
	}
	now := time.Now().UTC()
	var info *ErrorInfo
	switch {
	case errors.Is(cause, tasks.ErrCauseCancelled):
		info = &ErrorInfo{Code: CodeCancelled, Step: step, At: &now}
	case errors.Is(cause, tasks.ErrCauseTimeout):
		info = &ErrorInfo{Code: CodeTimeout, Step: step, At: &now}
		if run.limit > 0 {
			info.Params = map[string]any{"limit_seconds": int64(run.limit.Seconds())}
		}
	case errors.Is(cause, tasks.ErrCauseDiskLow):
		info = &ErrorInfo{Code: CodeDiskLow, Step: step, At: &now}
		// The guard's cause carries the space left on the file system that
		// fell below the limit.
		var low interface{ FreeBytes() int64 }
		if errors.As(cause, &low) {
			info.Params = map[string]any{"free_bytes": low.FreeBytes()}
		}
	}
	if info == nil {
		// Orderly shutdown (or a stop without a known cause): only the mark
		// of the run is cleared; the attempt and the manual marker stay and
		// the run the engine starts after the restart continues the area.
		if err := r.releaseArea(rctx, run); err != nil {
			slog.Warn("geodata: recording the stopped area failed; the next run start releases it", "area", run.area.ID, "error", err)
		}
		r.bumpVersion(rctx, run.wrote)
		return outcomeStopped
	}
	if err := r.recordFailure(rctx, run, *info); err != nil {
		slog.Warn("geodata: recording the stopped area failed", "area", run.area.ID, "error", err)
	}
	r.bumpVersion(rctx, run.wrote)
	return outcomeStopped
}

// bumpVersion bumps geodata.version after an area changed OSM tables or
// geodata files, so that every instance reloads its readers.
func (r *Reconciler) bumpVersion(ctx context.Context, wrote bool) {
	if !wrote {
		return
	}
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
	}
	v, err := BumpVersion(ctx, r.cfg.DB)
	if err != nil {
		slog.Warn("geodata: bumping the geodata version failed", "error", err)
		return
	}
	r.cfg.VersionChanged(ctx, v)
}

// sortedCellKinds returns the distinct known kinds of ks in the order of
// AllCellKinds.
func sortedCellKinds(ks []CellKind) []CellKind {
	var out []CellKind
	for _, k := range AllCellKinds {
		if slices.Contains(ks, k) {
			out = append(out, k)
		}
	}
	return out
}
