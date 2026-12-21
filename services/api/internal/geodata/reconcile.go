package geodata

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ReconcileKey is the task key and built-in schedule key of
// geodata.reconcile.
const ReconcileKey = "geodata.reconcile"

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
