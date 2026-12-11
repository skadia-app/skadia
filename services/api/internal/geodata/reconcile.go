package geodata

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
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

// workingWaiting is the working_step of an area whose map-data steps are
// done and whose grid steps wait for the map-data steps of the run's other
// areas (Reconciler.Run). The run still holds the area; a run that ends
// without getting to the grid pass leaves it to the next run, also when the
// worker died: ReleaseStaleAreas releases such an area without marking it
// interrupted, as no step of it was running.
const workingWaiting = "waiting"

// decisionCodes are the last_error codes that wait for an admin action
// instead of an automatic retry; NeedsDecision and the run's queries read
// them from here.
var decisionCodes = []string{CodeSourceTooOld, CodeDiskLow, CodeInterrupted, CodeTimeout, CodeCategoriesUnknown,
	CodeSourcesInvalid, CodeSourceGone}

// DiskPlanner estimates the work an area has to do (the work preview
// restricted to the area as it stands): the run checks the need of the whole
// area (AreaPlan.DiskNeed) before its first step and the need of each
// previewed step (PlanStep.DiskNeed) before it starts.
type DiskPlanner interface {
	DiskPlan(ctx context.Context, a Area) (AreaPlan, error)
}

// TimeLimiter returns the time limit of one area from its estimate
// (tasks.NoLimit = none). The estimate is the area's AreaPlan, or an empty
// one when no DiskPlanner is wired or planning failed.
type TimeLimiter interface {
	TimeLimit(p AreaPlan) time.Duration
}

// InventoryScanner updates the geo_artifacts rows of the given kinds inside
// the area's bbox from the files on disk (finalize).
type InventoryScanner interface {
	ScanArea(ctx context.Context, a Area, kinds []CellKind) error
}

// ReconcileConfig wires a Reconciler. DB and Steps are required.
type ReconcileConfig struct {
	DB    DB
	Steps StepRunner
	// DiskPlanner provides the estimate of an area, computed once when the
	// area starts; nil skips the checks before the area and its steps (the
	// disk guard still applies).
	DiskPlanner DiskPlanner
	// TimeLimiter provides the time limit per area from its estimate; nil
	// uses the task's MaxRuntime.
	TimeLimiter TimeLimiter
	// Inventory is the finalize scan; nil skips it.
	Inventory InventoryScanner
	// CheckDisk defaults to tasks.CheckDisk.
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// WindowOpen defaults to tasks.WindowOpen.
	WindowOpen func() bool
	// RequestRun requests a further run of geodata.reconcile; defaults to
	// tasks.RequestRun of the built-in schedule.
	RequestRun func(ctx context.Context, mode tasks.RequestMode) error
	// VersionChanged is called after a run bumped geodata.version; defaults
	// to capabilities.InvalidateCache.
	VersionChanged func(ctx context.Context, version int64)
	// RefreshSourceURLs brings the stored download and update URLs of the
	// sources in line with the catalogue at every run start, before any
	// step reads them; it returns the rows changed. nil: none. A failure is
	// logged and the run goes on with the stored URLs.
	RefreshSourceURLs func(ctx context.Context, q Querier) (int, error)
	// Phases run after the areas, in order, also when no area was eligible;
	// a phase made with LastPhase (the landmark phase) runs after all the
	// others, wherever it stands. A stopped run skips them.
	Phases []RunPhase
	// Policy returns the derived data policy; the run reads it once at its
	// start, decides the has-work rules on it and hands it to every step
	// (StepInput.Policy). nil: manual, download.
	Policy func() Policy
	// Versions is the environment of the input versions the run compares
	// the stored cells with (its Mode follows the run's policy).
	Versions VersionEnv
	// InventoryPass records every data directory at the start of each run,
	// before the areas, so that the run and the storage view see the files
	// as they are; nil skips it. A failure is logged.
	InventoryPass *InventoryPass
	// EmitEvent emits a scheduler event (tasks.EmitEvent). After the grid
	// pass (and before the run phases), the run emits EventChanged once with
	// the bboxes of the areas whose OSM rows changed (osmChanges.areaEnded),
	// also when it failed or was stopped in order; nil emits nothing. A
	// failure is logged and does not fail the run.
	EmitEvent func(ctx context.Context, key string, payload json.RawMessage) error
	// FirstRunChecks are the checks of features other tasks serve that
	// NotifyRequestedAreasReady applies at the end of every run, so that a
	// requester learns that the approved area finished its first run only
	// when all of its features settled. nil: reconcile work only.
	FirstRunChecks []FirstRunCheck
}

// RunPhase is work of a reconcile run after the areas: it reads what the
// run changed and may change more. wrote holds the grid kinds the steps of
// this run wrote, also those of a step that failed after it wrote cells;
// a phase may add the kinds it writes for the phases after it. A phase
// that works starts its own unit (rep.BeginUnit), so it does not run on the
// clock of the last area. wroteAny reports that the phase changed files or
// rows other instances read: the run bumps geodata.version once after the
// phases. An error fails the run; the following phases still run.
type RunPhase func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (wroteAny bool, err error)

// phaseRun is what the reconcile run tells its phases: runPhases puts it in
// the context the phases get (phaseRunOf). Outside a run (a phase called
// directly) there is none; the methods of a nil *phaseRun answer for an
// automatic run inside the maintenance window without a forced rebuild.
type phaseRun struct {
	// automatic: the schedule or the engine started the run, not an admin
	// (tasks.RunContext.AdminRequested). Admin actions on areas request
	// admin runs too, at any time of day.
	automatic bool
	// windowOpen: the maintenance window was open when the phases started.
	windowOpen bool
	// forcedTiles: an area of the run carried the admin's forced rebuild
	// (op rebuild) and the run wrote routing tiles.
	forcedTiles bool

	final bool       // runPhases runs the phases LastPhase put off
	last  []RunPhase // the phases LastPhase put off
}

// maintenance reports whether the run is an automatic one inside the
// maintenance window: the time for heavy work nobody asked for right now.
func (p *phaseRun) maintenance() bool { return p == nil || (p.automatic && p.windowOpen) }

// forced reports whether the run carried an admin's forced rebuild of
// routing tiles.
func (p *phaseRun) forced() bool { return p != nil && p.forcedTiles }

type phaseRunKey struct{}

// phaseRunOf returns the run of the phase called with ctx; nil outside a
// reconcile run.
func phaseRunOf(ctx context.Context) *phaseRun {
	pr, _ := ctx.Value(phaseRunKey{}).(*phaseRun)
	return pr
}

// LastPhase returns ph as a phase that runs after every other phase of the
// reconcile run, whatever its place in ReconcileConfig.Phases: it sees in
// wrote what all the others wrote (the landmark phase must see the routing
// tiles the cleanup phase deleted). Several such phases keep their order.
// Called outside a run it runs ph at once.
func LastPhase(ph RunPhase) RunPhase {
	return func(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool) (bool, error) {
		if pr := phaseRunOf(ctx); pr != nil && !pr.final {
			pr.last = append(pr.last, ph)
			return false, nil
		}
		return ph(ctx, rep, wrote)
	}
}

// NewReconcileConfig returns the configuration of the apply run with the
// three estimate and inventory hooks over the work preview: NewDiskPlanner(env),
// NewTimeLimiter(settings) and NewInventoryScanner(db, env.Volumes.Dirs). The
// disk check is env.CheckDisk, the policy and the version environment are
// those of the preview (env.Policy, env.Versions), and the source URLs follow
// the catalogue at every run start (RefreshSourceURLs); the other hooks keep
// their defaults. env.DB defaults to db.
func NewReconcileConfig(db DB, steps StepRunner, env PlanEnv, settings tasks.SettingsSource) ReconcileConfig {
	if env.DB == nil {
		env.DB = db
	}
	return ReconcileConfig{
		DB: db, Steps: steps,
		DiskPlanner: NewDiskPlanner(env), TimeLimiter: NewTimeLimiter(settings),
		Inventory:         NewInventoryScanner(db, env.Volumes.Dirs),
		CheckDisk:         env.CheckDisk,
		RefreshSourceURLs: RefreshSourceURLs,
		Policy:            env.policy,
		Versions:          env.versionEnv(Policy{}),
	}
}

var (
	_ DiskPlanner      = PreviewPlanner{}
	_ TimeLimiter      = SettingsTimeLimiter{}
	_ InventoryScanner = AreaInventory{}
)

// Reconciler applies areas: the run of geodata.reconcile.
type Reconciler struct {
	cfg ReconcileConfig
}

// NewReconciler returns a reconciler; missing hooks get their defaults.
func NewReconciler(cfg ReconcileConfig) *Reconciler {
	if cfg.CheckDisk == nil {
		cfg.CheckDisk = tasks.CheckDisk
	}
	if cfg.WindowOpen == nil {
		cfg.WindowOpen = tasks.WindowOpen
	}
	if cfg.RequestRun == nil {
		cfg.RequestRun = requestReconcile
	}
	if cfg.VersionChanged == nil {
		cfg.VersionChanged = func(context.Context, int64) { capabilities.InvalidateCache() }
	}
	if cfg.Policy == nil {
		cfg.Policy = func() Policy { return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload} }
	}
	return &Reconciler{cfg: cfg}
}

// requestReconcile requests a run of geodata.reconcile through its built-in
// schedule (tasks.RequestRun): the default RequestRun hook.
func requestReconcile(ctx context.Context, mode tasks.RequestMode) error {
	_, err := tasks.RequestRun(ctx, ReconcileKey, mode)
	return err
}

// ---------------------------------------------------------------------------
// Eligibility and order
// ---------------------------------------------------------------------------

// Eligible reports whether the area is applied by a run at now: work is
// pending and an admin asked for it (one attempt, whatever happened before)
// or it is neither waiting for its next attempt nor for a decision.
func Eligible(a Area, now time.Time) bool {
	if !a.Pending() {
		return false
	}
	if a.ManualRequestedAt != nil {
		return true
	}
	if a.NextAttemptAt != nil && a.NextAttemptAt.After(now) {
		return false
	}
	return a.LastError == nil || !NeedsDecision(a.LastError.Code)
}

// removing reports whether the area waits for a removal.
func (a Area) removing() bool { return a.HasOp(OpDelete) || a.HasOp(OpRemoveOSM) }

// orderAreas sorts areas in the order a run applies them: removals first
// (space is freed before it is needed), then areas an admin asked for in
// the order of the requests, then the others by id.
func orderAreas(as []Area) {
	rank := func(a Area) int {
		switch {
		case a.removing():
			return 0
		case a.ManualRequestedAt != nil:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(as, func(x, y Area) int {
		if c := cmp.Compare(rank(x), rank(y)); c != 0 {
			return c
		}
		if rank(x) == 1 {
			if c := x.ManualRequestedAt.Compare(*y.ManualRequestedAt); c != 0 {
				return c
			}
		}
		return cmp.Compare(x.ID, y.ID)
	})
}

func reconcileNow(ctx context.Context, q Querier) (time.Time, error) {
	var now time.Time
	err := q.QueryRow(ctx, `SELECT now()`).Scan(&now)
	return now, err
}

// ---------------------------------------------------------------------------
// Run start and the run-now hook
// ---------------------------------------------------------------------------

// ReleaseStaleAreas handles areas whose working_job_id names a job that is
// no longer running. A job that ended as an orderly shutdown only loses the
// mark, and so does an area that waited for the grid pass (workingWaiting):
// no step of it was running. Any other area was left interrupted: such an
// area is not applied automatically again until an admin acts on it. The
// manual marker of an interrupted area is cleared when it predates the job
// (that job's attempt used it), so the area cannot run into the same end
// again by itself.
func ReleaseStaleAreas(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		WITH stale AS (
			SELECT a.id, a.working_step,
			       j.error IS NOT DISTINCT FROM 'shutdown' OR a.working_step IS NOT DISTINCT FROM $2 AS released,
			       j.started_at
			  FROM geo_areas a
			  LEFT JOIN background_jobs j ON j.id = a.working_job_id
			 WHERE a.working_job_id IS NOT NULL
			   AND j.status IS DISTINCT FROM 'running'
			   FOR UPDATE OF a
		)
		UPDATE geo_areas a
		   SET last_error = CASE WHEN s.released THEN a.last_error
		                         ELSE jsonb_strip_nulls(jsonb_build_object('code', $1::text, 'step', s.working_step, 'at', now())) END,
		       next_attempt_at = CASE WHEN s.released THEN a.next_attempt_at ELSE NULL END,
		       manual_requested_at = CASE WHEN NOT s.released AND (s.started_at IS NULL OR a.manual_requested_at <= s.started_at)
		                                  THEN NULL ELSE a.manual_requested_at END,
		       manual_ignore_disk = CASE WHEN NOT s.released AND (s.started_at IS NULL OR a.manual_requested_at <= s.started_at)
		                                 THEN false ELSE a.manual_ignore_disk END,
		       working_job_id = NULL, working_step = NULL, updated_at = now()
		  FROM stale s
		 WHERE a.id = s.id`, CodeInterrupted, workingWaiting)
	if err != nil {
		return 0, fmt.Errorf("release stale areas: %w", err)
	}
	return tag.RowsAffected(), nil
}

// MarkPendingManual is the run-now hook of geodata.reconcile: it sets the
// manual marker on every area that has work pending, is not blocked by a
// code that needs a decision, is not being applied and has no marker yet,
// so that "run now" applies all waiting areas, also outside the maintenance
// window. An existing marker and its disk override are kept; the hook never
// sets the override.
func MarkPendingManual(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE geo_areas a
		   SET manual_requested_at = now(), updated_at = now()
		 WHERE a.manual_requested_at IS NULL
		   AND (a.desired_rev > a.applied_rev OR a.refresh_requested_at IS NOT NULL)
		   AND COALESCE(a.last_error->>'code', '') <> ALL($1::text[])
		   AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.id = a.working_job_id AND j.status = 'running')`,
		decisionCodes)
	if err != nil {
		return 0, fmt.Errorf("mark pending areas: %w", err)
	}
	return tag.RowsAffected(), nil
}

// AreaVolumes returns the volumes the features of all existing areas write
// to (the VolumesFn of geodata.reconcile).
func AreaVolumes(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT f FROM geo_areas, unnest(features) AS f`)
	if err != nil {
		return nil, fmt.Errorf("area volumes: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("area volumes: %w", err)
	}
	var fs []Feature
	for _, k := range keys {
		if f := Feature(k); f.Valid() {
			fs = append(fs, f)
		}
	}
	return VolumesFor(fs), nil
}

// ---------------------------------------------------------------------------
// Run
// ---------------------------------------------------------------------------

// areaOutcome is how the work on one area ended.
type areaOutcome int

const (
	outcomeSkipped    areaOutcome = iota // not started (no longer eligible, window closed)
	outcomeApplied                       // finalize succeeded (or the area was deleted)
	outcomeFailed                        // a step failed; counts against the run
	outcomeNoRoom                        // insufficient_disk again: recorded, not counted
	outcomeStopped                       // the run context ended
	outcomeWindowWait                    // left for the maintenance window
	outcomeWaiting                       // map-data steps done; the grid pass finishes it
)

// Message codes of a failed run (tasks.Reporter.SetMessage). The run sets
// one just before it ends with an ordinary error, replacing an
// informational message an earlier phase set (geodata.cleanup.*); the error
// text stays as the detail.
const (
	// MessageAreasFailed: areas of the run failed. Params: failed, total
	// (the areas the run applied or failed), and landmarks_failed (true)
	// when the landmark preprocessing failed as well.
	MessageAreasFailed = "geodata.errors.areas_failed"
	// MessageLandmarksFailed: the landmark preprocessing failed. Params:
	// failures (the failures on the same tiles, which the backoff counts).
	MessageLandmarksFailed = "geodata.errors.landmarks_failed"
)

// areasFailedError is the error of a run in which areas failed.
type areasFailedError struct{ failed, total int }

func (e *areasFailedError) Error() string {
	return fmt.Sprintf("geodata: %d of %d areas failed", e.failed, e.total)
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

// failureMessage returns the message of a run that failed with err:
// MessageAreasFailed when areas failed, MessageLandmarksFailed when only the
// landmark preprocessing failed, else no code (the error text alone).
func failureMessage(err error) (string, map[string]any) {
	lm := findStepError(err, CodeLandmarksFailed)
	if af, ok := errors.AsType[*areasFailedError](err); ok {
		params := map[string]any{"failed": af.failed, "total": af.total}
		if lm != nil {
			params["landmarks_failed"] = true
		}
		return MessageAreasFailed, params
	}
	if lm != nil {
		failures := 0
		if n, ok := lm.Params["failures"].(int); ok {
			failures = n
		}
		return MessageLandmarksFailed, map[string]any{"failures": failures}
	}
	return "", nil
}

// findStepError returns the first StepError with code in err's tree
// (errors.As stops at the first StepError of any code).
func findStepError(err error, code string) *StepError {
	if err == nil {
		return nil
	}
	if se, ok := err.(*StepError); ok && se.Code == code {
		return se
	}
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if se := findStepError(e, code); se != nil {
				return se
			}
		}
	case interface{ Unwrap() error }:
		return findStepError(u.Unwrap(), code)
	}
	return nil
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

// forcedTileRebuild reports whether an area of queue with routing tiles was
// attempted with the admin's forced rebuild (op rebuild).
func forcedTileRebuild(queue []Area, attempted map[string]Work) bool {
	for _, a := range queue {
		if w, ok := attempted[a.ID]; ok && w.HasOp(OpRebuild) && a.HasFeature(FeatureRoutingBadRouter) {
			return true
		}
	}
	return false
}

// runPhases runs the run phases in order, those of LastPhase after the
// others, and bumps geodata.version once when one of them changed anything.
// The phases find pr in their context (phaseRunOf). It returns their errors
// joined.
func (r *Reconciler) runPhases(ctx context.Context, rep tasks.Reporter, wrote map[CellKind]bool, pr *phaseRun) error {
	ctx = context.WithValue(ctx, phaseRunKey{}, pr)
	var (
		errs     []error
		wroteAny bool
	)
	run := func(phases []RunPhase) {
		for _, ph := range phases {
			if ctx.Err() != nil {
				return
			}
			w, err := ph(ctx, rep, wrote)
			wroteAny = wroteAny || w
			if err != nil {
				slog.Warn("geodata: run phase failed", "error", err)
				errs = append(errs, err)
			}
		}
	}
	run(r.cfg.Phases)
	pr.final = true
	run(pr.last)
	r.bumpVersion(ctx, wroteAny)
	return errors.Join(errs...)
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

// ---------------------------------------------------------------------------
// One area
// ---------------------------------------------------------------------------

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
	res, stepErr := r.cfg.Steps.RunStep(ctx, step, StepInput{
		JobID: run.jobID, Area: run.area, Work: run.work, Attempt: cloneAttempt(run.attempt),
		Reporter: rep, IgnoreDisk: run.ignoreDisk, Policy: run.policy,
	})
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

// reconcileNopReporter is used when a run context carries no reporter (tests, tools).
type reconcileNopReporter struct{}

func (reconcileNopReporter) SetPhase(string)                   {}
func (reconcileNopReporter) SetTotal(int64)                    {}
func (reconcileNopReporter) SetProgress(int64)                 {}
func (reconcileNopReporter) SetMessage(string, map[string]any) {}
func (reconcileNopReporter) BeginUnit(string, time.Duration)   {}
func (reconcileNopReporter) PauseDiskGuard(bool)               {}
