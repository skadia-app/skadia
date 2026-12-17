package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Message codes of geodata.offline_map (tasks.Reporter.SetMessage).
const (
	// MessageOfflineProgress: the run works on a cell. Params: done (units
	// finished), total (units of the work list), cell ("overview" or
	// "6/<x>/<y>").
	MessageOfflineProgress = "geodata.offline.progress"
	// MessageOfflineCellsFailed: cells of the run failed. Params: failed,
	// total (the units of the work list).
	MessageOfflineCellsFailed = "geodata.errors.offline_cells_failed"
)

// Failure codes of an offline map cell (geo_offline_cells.error.code),
// besides CodeInsufficientDisk, CodeTimeout, CodeDiskLow, CodeInterrupted
// and CodeCancelled.
const (
	// CodeUpstreamUnavailable: the upstream build host kept failing after
	// the backoff; retried after a day.
	CodeUpstreamUnavailable = "upstream_unavailable"
	// CodeUpstreamBuildGone: the build answered 404 (or changed) during the
	// cell; the next run resolves the build again.
	CodeUpstreamBuildGone = "upstream_build_gone"
	// CodeSchemaMismatch: the resolved build carries another tile schema
	// major than offlinemap.SchemaMajor; retried by every run.
	CodeSchemaMismatch = "schema_mismatch"
	// CodeVerifyFailed: the written archive did not verify; retried after
	// a day.
	CodeVerifyFailed = "verify_failed"
	// CodeStoreFailed: writing or publishing the archive failed; retried
	// after a day.
	CodeStoreFailed = "store_failed"
)

const (
	// OfflineGarbageGrace is how long a superseded archive stays in the
	// store, so readers that loaded the previous manifest can finish.
	OfflineGarbageGrace = 10 * time.Minute
	// offlineOrphanAge is the age from which a store object that no row
	// names is deleted (a crash between upload and commit).
	offlineOrphanAge = time.Hour
	// offlineProbeFileAge is the age from which a leftover write probe file
	// in the scratch directory is deleted.
	offlineProbeFileAge = time.Hour
	// offlineRetryDelay is the wait before an automatic run retries a cell
	// that failed with a code that retries after a day.
	offlineRetryDelay = 24 * time.Hour
	// offlineStartBytesPerSecond is the assumed upstream throughput until
	// one was measured.
	offlineStartBytesPerSecond = 5e6
	// offlineMinUnitLimit is the lower bound of a cell's time limit.
	offlineMinUnitLimit = time.Hour
	// offlineMeasureMinBytes is the smallest download that updates the
	// measured throughput.
	offlineMeasureMinBytes = 4 << 20
	// offlineFinishTimeout bounds the bookkeeping after the cells of a run
	// that was stopped.
	offlineFinishTimeout = time.Minute
	// offlineErrorMessageMax bounds the error text stored with a cell.
	offlineErrorMessageMax = 500
)

// OfflineSettings reads the settings of geodata.offline_map at each run.
type OfflineSettings struct {
	Source tasks.SettingsSource // nil: the registered defaults
}

func (s OfflineSettings) value(key string) string {
	if s.Source != nil {
		if v := s.Source.Get(key).Value; v != "" {
			return v
		}
	}
	return settings.KeysByKey[key].Default
}

// RefreshDays returns geodata.offline_refresh_days: the age of the oldest
// build of the cells of auto-update areas that starts a move.
func (s OfflineSettings) RefreshDays() int {
	n, err := settings.ParseGeodataOfflineRefreshDays(s.value(settings.GeodataOfflineRefreshDaysKey))
	if err != nil {
		n, _ = strconv.Atoi(settings.DefaultGeodataOfflineRefreshDays)
	}
	return n
}

// MoveBudgetBytes returns geodata.offline_move_budget_gb in bytes: the
// downloads of the budgeted units of one run (cause refresh and move work;
// the overview and the cells of an admin change or area update are built
// beyond it); 0 means no bound.
func (s OfflineSettings) MoveBudgetBytes() int64 {
	gb, err := settings.ParseGeodataOfflineMoveBudgetGB(s.value(settings.GeodataOfflineMoveBudgetGBKey))
	if err != nil {
		gb, _ = strconv.ParseInt(settings.DefaultGeodataOfflineMoveBudgetGB, 10, 64)
	}
	return gb << 30
}

// LimitsOff reports whether tasks.geodata_max_runtime_hours = 0 switches
// the time limits of the cells off.
func (s OfflineSettings) LimitsOff() bool {
	return tasks.GeodataMaxRuntime(s.Source) == tasks.NoLimit
}

// OfflineConfig wires an OfflineBuilder. DB, Store, ScratchDir and
// Upstream are required.
type OfflineConfig struct {
	DB         DB
	Store      offlinemap.Store
	ScratchDir string // OFFLINE_MAP_DIR/scratch (offlinemap.ScratchDir)
	// Upstream is the process's one client of the upstream build host; its
	// slots bound the concurrent requests of builds and plan estimates.
	Upstream *offlinemap.Upstream
	Settings OfflineSettings
	// Request requests a further run of geodata.offline_map; defaults to
	// tasks.RequestRun of its built-in schedule.
	Request func(ctx context.Context, mode tasks.RequestMode) error
	// Invalidate drops cached capabilities (capabilities.InvalidateCache)
	// after the overview was published or removed; nil does nothing.
	Invalidate func()
	// AfterRun is called at the end of every run that kept its job: the
	// first-run notification of area requests hangs here and checks every
	// request still due, whichever areas the run settled. nil does
	// nothing; an error is logged.
	AfterRun func(ctx context.Context, q Querier) error
	// Now defaults to time.Now (ages of store objects and scratch files).
	Now func() time.Time
	// WindowOpen defaults to tasks.WindowOpen.
	WindowOpen func() bool
	// CheckDisk defaults to tasks.CheckDisk.
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// Sleep waits for the grace of superseded archives at the end of a run
	// (default: a timer honouring ctx).
	Sleep func(ctx context.Context, d time.Duration) error
}

// OfflineBuilder is the run of geodata.offline_map: it brings the published
// cells and overview of the offline map to the desired set of the offline
// areas.
type OfflineBuilder struct {
	cfg OfflineConfig
	// budgetBytes overrides the download budget of the settings when
	// positive (tests: archives of a few kilobytes).
	budgetBytes int64
	// measureMinBytes overrides offlineMeasureMinBytes when positive
	// (tests: archives of a few kilobytes).
	measureMinBytes int64
}

// NewOfflineBuilder returns a builder; missing hooks get their defaults.
func NewOfflineBuilder(cfg OfflineConfig) *OfflineBuilder {
	if cfg.Request == nil {
		cfg.Request = func(ctx context.Context, mode tasks.RequestMode) error {
			_, err := tasks.RequestRun(ctx, OfflineMapKey, mode)
			return err
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.WindowOpen == nil {
		cfg.WindowOpen = tasks.WindowOpen
	}
	if cfg.CheckDisk == nil {
		cfg.CheckDisk = tasks.CheckDisk
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
	}
	return &OfflineBuilder{cfg: cfg}
}

// Upstream returns the builder's upstream client (shared with the plan's
// estimates).
func (b *OfflineBuilder) Upstream() *offlinemap.Upstream { return b.cfg.Upstream }

// offlineCellsFailedError is the error of a run in which cells failed.
type offlineCellsFailedError struct{ failed, total int }

func (e *offlineCellsFailedError) Error() string {
	return fmt.Sprintf("offline map: %d of %d cells failed", e.failed, e.total)
}

var (
	// errOfflineFenced: a publish found the run's job no longer running or
	// the cell no longer claimed by it (fencing); the run stops.
	errOfflineFenced = fmt.Errorf("offline map: the run lost its claim: %w", tasks.ErrCauseOwnershipLost)
	// errOfflineWindow and errOfflineBudget end the loop over the cells
	// without a failure: the rest waits for the window or the next run.
	errOfflineWindow = errors.New("offline map: maintenance window closed")
	errOfflineBudget = errors.New("offline map: download budget used up")
)

// Run brings the offline map to the desired set: clean-up, the
// work list, one unit of work per cell, then the end of a move, the hooks
// and the garbage of the run. When cells failed it ends with
// MessageOfflineCellsFailed.
func (b *OfflineBuilder) Run(ctx context.Context, rc tasks.RunContext) error {
	rep := rc.Reporter
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	err := b.run(ctx, rc, rep)
	if err != nil && ctx.Err() == nil {
		if f, ok := errors.AsType[*offlineCellsFailedError](err); ok {
			rep.SetMessage(MessageOfflineCellsFailed, map[string]any{"failed": f.failed, "total": f.total})
		} else {
			rep.SetMessage("", nil)
		}
	}
	return err
}

// offlineRun is the state of one run.
type offlineRun struct {
	b     *OfflineBuilder
	db    DB
	rep   tasks.Reporter
	jobID string
	plan  *offlinePlan
	total int

	// Upstream builds seen in this run.
	sources     map[string]*offlinemap.Source
	opened      []*offlinemap.Source // every upstream source the run opened (downloadedBytes)
	openErr     map[string]error     // builds that failed to open for good (schema mismatch)
	resolution  *offlinemap.Resolution
	latest      string
	upstreamErr error // the upstream gave up after its backoff: no more downloads this run

	// unitRefs are the inputs of the unit in progress, recorded with its
	// failure (offlineCellError).
	unitRefs []offlinemap.InputRef

	budget int64 // 0 = no bound
	// budgetedDownloaded and budgetedBuilt count the downloads and the
	// units of the budgeted work (offlineWork.budgeted): only they spend
	// the budget.
	budgetedDownloaded int64
	budgetedBuilt      int
	// cellsBuilt and overviewBuilt count the published units (the run's
	// metadata).
	cellsBuilt      int
	overviewBuilt   bool
	done, failed    int
	overviewChanged bool
	windowDeferred  bool
}

func (b *OfflineBuilder) run(ctx context.Context, rc tasks.RunContext, rep tasks.Reporter) error {
	cfg := b.cfg
	if _, err := uuid.Parse(rc.JobID); err != nil {
		return fmt.Errorf("offline map: run without a job id")
	}
	if cfg.DB == nil || cfg.Store == nil || cfg.Upstream == nil || cfg.ScratchDir == "" {
		return errors.New("offline map: builder not configured (database, store, upstream or scratch directory missing)")
	}
	r := &offlineRun{b: b, db: cfg.DB, rep: rep, jobID: rc.JobID,
		sources: map[string]*offlinemap.Source{}, openErr: map[string]error{}}

	// 1. Clean up: it only removes data, so the disk guard pauses.
	rep.PauseDiskGuard(true)
	r.cleanup(ctx)
	rep.PauseDiskGuard(false)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	// 2. Desired set, rows, moves, work list.
	if err := r.load(ctx, !rc.AdminRequested()); err != nil {
		return err
	}
	if err := r.startMove(ctx); err != nil {
		return err
	}
	work := r.plan.workList()
	r.total = len(work)
	r.budget = cfg.Settings.MoveBudgetBytes()
	if b.budgetBytes > 0 {
		r.budget = b.budgetBytes
	}
	if st := r.plan.state; st.MoveRequestedAt != nil && st.MoveSince != nil && !st.MoveRequestedAt.After(*st.MoveSince) {
		// The move an admin asked for, with its size shown, runs: it is
		// not bounded. A request whose move could not start (no usable
		// build) lifts nothing.
		r.budget = 0
	}
	if len(work) > 0 {
		slog.Info("geodata: offline map run", "units", len(work), "move", r.plan.state.MoveSince != nil,
			"target", derefString(r.plan.state.TargetBuild))
	}

	// 3. The cells.
	loopErr := r.loop(ctx, work)

	// 4. After the cells. Bookkeeping runs also when the run was stopped.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), offlineFinishTimeout)
	defer cancel()
	r.persistLatest(fctx)
	lost := errors.Is(loopErr, tasks.ErrCauseOwnershipLost) || errors.Is(context.Cause(ctx), tasks.ErrCauseOwnershipLost)
	if !lost {
		r.recordMetadata(fctx)
		if err := r.finishMove(fctx); err != nil {
			slog.Warn("geodata: offline map: ending the move failed", "error", err)
		}
	}
	if r.overviewChanged && cfg.Invalidate != nil {
		cfg.Invalidate()
	}
	if !lost && cfg.AfterRun != nil {
		if err := cfg.AfterRun(fctx, r.db); err != nil {
			slog.Warn("geodata: offline map: after-run hook failed", "error", err)
		}
	}
	if r.windowDeferred && !lost {
		if err := cfg.Request(fctx, tasks.Automatic); err != nil {
			slog.Warn("geodata: offline map: requesting a run for the window failed", "error", err)
		}
	}
	if loopErr == nil && ctx.Err() == nil {
		rep.PauseDiskGuard(true)
		r.gc(ctx)
		r.waitForGarbage(ctx)
		rep.PauseDiskGuard(false)
	}

	// 5. Outcome.
	switch {
	case loopErr != nil:
		return loopErr
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case r.failed > 0:
		return &offlineCellsFailedError{failed: r.failed, total: r.total}
	}
	if r.total > 0 {
		rep.SetMessage("", nil)
	}
	return nil
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// load reads the desired set, the state and the cells, and seeds the
// upstream client with the stored newest build.
func (r *offlineRun) load(ctx context.Context, automatic bool) error {
	desired, err := DesiredOffline(ctx, r.db)
	if err != nil {
		return err
	}
	st, err := loadOfflineState(ctx, r.db)
	if err != nil {
		return err
	}
	rows, err := loadOfflineCells(ctx, r.db)
	if err != nil {
		return err
	}
	if st.LatestBuild != nil && st.LatestCheckedAt != nil {
		r.b.cfg.Upstream.SeedLatest(*st.LatestBuild, *st.LatestCheckedAt)
	}
	r.plan = newOfflinePlan(desired, st, rows, automatic)
	return nil
}

// loop runs the units in order. It returns nil when the list was worked
// off or left for the window or the budget; the stop cause or a fencing,
// database or claim error otherwise.
func (r *offlineRun) loop(ctx context.Context, work []offlineWork) error {
	for _, w := range work {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		err := r.unit(ctx, w)
		r.done++
		switch {
		case errors.Is(err, errOfflineWindow):
			r.windowDeferred = true
			slog.Info("geodata: offline map: maintenance window closed, the rest waits for it", "left", len(work)-r.done+1)
			return nil
		case errors.Is(err, errOfflineBudget):
			slog.Info("geodata: offline map: download budget used, the rest waits for the next run",
				"downloaded", r.budgetedDownloaded, "budget", r.budget, "left", len(work)-r.done+1)
			return nil
		case err != nil:
			return err
		}
	}
	return nil
}

// unit works on one cell (or the overview).
func (r *offlineRun) unit(ctx context.Context, w offlineWork) error {
	cfg := r.b.cfg
	label := w.target.String()
	r.unitRefs = w.refs
	if r.plan.automatic && !cfg.WindowOpen() {
		return errOfflineWindow
	}
	if w.downloads() && r.upstreamErr != nil {
		return nil // left for the next run: the upstream gave up in this run
	}
	r.gc(ctx)
	claimed, ok, err := r.claim(ctx, label)
	if err != nil {
		return err
	}
	if !ok {
		slog.Info("geodata: offline map cell held by another run", "cell", label)
		return nil
	}
	if !equalStringPtr(claimed.key, w.rowKey) {
		// Published or removed by someone else since the list was made:
		// the next run decides again.
		return r.release(ctx, label)
	}
	// The lower bound covers what comes before the download is known (a
	// removal; opening the source and reading the cell's directories in
	// PrepareCell); build begins the unit again with the limit of its
	// download.
	r.rep.BeginUnit(label, r.unitLimit(0))
	r.rep.SetMessage(MessageOfflineProgress, map[string]any{"done": r.done, "total": r.total, "cell": label})
	if w.kind == offlineRemove {
		return r.remove(ctx, label)
	}
	return r.build(ctx, w, claimed)
}

// unitLimit returns the time limit of a cell that downloads n bytes: three
// times the estimate at the measured throughput, at least an hour;
// tasks.NoLimit when the limits are switched off.
func (r *offlineRun) unitLimit(n int64) time.Duration {
	if r.b.cfg.Settings.LimitsOff() {
		return tasks.NoLimit
	}
	bps := offlineStartBytesPerSecond
	if v := r.plan.state.BytesPerSecond; v != nil && *v > 0 && !math.IsInf(*v, 0) && !math.IsNaN(*v) {
		bps = *v
	}
	sec := min(3*float64(n)/bps, maxEstimate.Seconds())
	return max(offlineMinUnitLimit, time.Duration(sec*float64(time.Second)))
}

// build cuts the claimed cell from its source, checks the disk, writes,
// verifies and publishes it.
func (r *offlineRun) build(ctx context.Context, w offlineWork, claimed claimedCell) error {
	cfg := r.b.cfg
	label := w.target.String()
	limit := r.unitLimit(0) // the limit unit() began with

	var (
		src *offlinemap.Source
		own offlinemap.Object
		err error
	)
	if w.rule == offlineFromOwn {
		src, own, err = r.ownSource(ctx, claimed)
		if err != nil {
			if ctx.Err() != nil {
				return r.stop(ctx, label, limit)
			}
			// The cell's own archive cannot be read: download instead.
			slog.Warn("geodata: offline map: own archive unreadable, downloading", "cell", label, "error", err)
			w.rule = offlineFromTarget
			if r.upstreamErr != nil {
				return r.release(ctx, label)
			}
		} else {
			defer own.Close()
		}
	}
	if src == nil {
		src, err = r.upstreamSource(ctx, w.rule)
		if err != nil {
			return r.failOrStop(ctx, label, err, true, limit)
		}
	}

	relevance := offlinemap.OverviewRelevance()
	if !w.target.Overview {
		relevance = w.spec.Relevance()
	}
	plan, err := offlinemap.PrepareCell(ctx, src, w.target, relevance)
	if errors.Is(err, offlinemap.ErrNothingToBuild) {
		return r.remove(ctx, label)
	}
	if err != nil {
		return r.failOrStop(ctx, label, r.sourceErr(src, err), src.Upstream(), limit)
	}
	var download int64
	if src.Upstream() {
		download = int64(plan.DownloadBytes)
	}
	if w.budgeted() && r.budget > 0 && r.budgetedBuilt > 0 && r.budgetedDownloaded+download > r.budget {
		if err := r.release(ctx, label); err != nil {
			return err
		}
		return errOfflineBudget
	}
	limit = r.unitLimit(download)
	r.rep.BeginUnit(label, limit) // again, now with the limit of the download (see unit)

	need := tasks.VolumeNeed{Volume: tasks.VolumeOfflineMap, Measured: true}
	if cfg.Store.Kind() == offlinemap.StoreKindLocal {
		grace, err := r.graceBytes(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return r.stop(ctx, label, limit)
			}
			return err
		}
		need.Persistent = int64(plan.FileBytes) + grace
	} else {
		need.Transient = int64(plan.FileBytes)
	}
	if chk := cfg.CheckDisk(ctx, tasks.DiskNeed{Volumes: []tasks.VolumeNeed{need}}); !chk.OK {
		var missing int64
		for _, m := range chk.Missing {
			missing += m.Bytes
		}
		params := map[string]any{"bytes": missing}
		msg := "not enough free space for the cell"
		if len(chk.Errors) > 0 {
			msg = strings.Join(chk.Errors, "; ")
		}
		return r.fail(ctx, label, CodeInsufficientDisk, params, errors.New(msg))
	}

	name, ok := offlinemap.TempFileName(w.target, r.jobID)
	if !ok {
		return fmt.Errorf("offline map: job id %q not usable in a file name", r.jobID)
	}
	if err := os.MkdirAll(cfg.ScratchDir, 0o755); err != nil {
		return r.fail(ctx, label, CodeStoreFailed, nil, err)
	}
	path := filepath.Join(cfg.ScratchDir, name)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return r.fail(ctx, label, CodeStoreFailed, nil, err)
	}
	r.rep.SetTotal(int64(plan.FileBytes))
	r.rep.SetProgress(0)
	readBefore := src.BytesRead()
	started := time.Now()
	res, err := plan.Write(ctx, path, func(done, _ int64) { r.rep.SetProgress(done) })
	if err != nil {
		_ = os.Remove(path)
		return r.failOrStop(ctx, label, r.sourceErr(src, err), src.Upstream(), limit)
	}
	defer func() { _ = os.Remove(path) }() // gone after a publish (local store) or uploaded
	if src.Upstream() {
		r.measure(ctx, src.BytesRead()-readBefore, time.Since(started))
	}
	if w.budgeted() {
		r.budgetedDownloaded += download
		r.budgetedBuilt++
	}
	origin := "upstream"
	if !src.Upstream() {
		origin = "shrink"
	}
	return r.publish(ctx, w, res, origin, claimed.startedAt, limit)
}

// graceBytes returns the size of the superseded archives still inside
// their grace (OfflineGarbageGrace): a local store keeps them on the volume
// beside the new archives until a later collection, so the disk check of a
// cell counts them. An archive that cannot be opened counts nothing.
func (r *offlineRun) graceBytes(ctx context.Context) (int64, error) {
	rows, err := r.db.Query(ctx, `
		SELECT key FROM geo_offline_garbage WHERE superseded_at >= now() - make_interval(secs => $1)`,
		OfflineGarbageGrace.Seconds())
	if err != nil {
		return 0, fmt.Errorf("read the offline map garbage: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read the offline map garbage: %w", err)
	}
	var n int64
	for _, k := range keys {
		obj, err := r.b.cfg.Store.Open(ctx, k)
		if err != nil {
			if !errors.Is(err, offlinemap.ErrNotFound) && ctx.Err() == nil {
				slog.Warn("geodata: offline map: sizing a superseded archive failed", "key", k, "error", err)
			}
			continue
		}
		n += obj.Size()
		_ = obj.Close()
	}
	return n, nil
}

// ownSource opens the claimed cell's published archive as the source of a
// shrink. The caller closes the object.
func (r *offlineRun) ownSource(ctx context.Context, c claimedCell) (*offlinemap.Source, offlinemap.Object, error) {
	if c.key == nil || c.build == nil {
		return nil, nil, errors.New("cell has no archive")
	}
	obj, err := r.b.cfg.Store.Open(ctx, *c.key)
	if err != nil {
		return nil, nil, err
	}
	src, err := offlinemap.OpenObjectSource(ctx, obj, *c.build)
	if err != nil {
		_ = obj.Close()
		return nil, nil, err
	}
	return src, obj, nil
}

// sourceErr marks a failure of an upstream source: a build that is gone is
// not reused by the rest of the run.
func (r *offlineRun) sourceErr(src *offlinemap.Source, err error) error {
	if src.Upstream() && errors.Is(err, offlinemap.ErrBuildGone) {
		r.forgetBuild(src.Build())
	}
	return err
}

// forgetBuild drops a build that answered 404 from the run's caches.
func (r *offlineRun) forgetBuild(build string) {
	delete(r.sources, build)
	if r.resolution != nil && (r.resolution.Build == build || r.resolution.Latest == build) {
		r.resolution = nil
	}
	if r.latest == build {
		r.latest = ""
	}
}

// open returns the run's source of an upstream build, opening it once.
func (r *offlineRun) open(ctx context.Context, build string) (*offlinemap.Source, error) {
	if s, ok := r.sources[build]; ok {
		return s, nil
	}
	if err, ok := r.openErr[build]; ok {
		return nil, err
	}
	s, err := r.b.cfg.Upstream.Open(ctx, build)
	switch {
	case err == nil:
		r.sources[build] = s
		r.opened = append(r.opened, s)
		return s, nil
	case errors.Is(err, offlinemap.ErrSchemaMismatch):
		r.openErr[build] = err
	case errors.Is(err, offlinemap.ErrBuildGone):
		r.forgetBuild(build)
	}
	return nil, err
}

// resolve returns the run's resolution (Resolve: newest served Monday
// build, else newest served build), resolving once per run unless a build
// of it went away.
func (r *offlineRun) resolve(ctx context.Context) (offlinemap.Resolution, error) {
	if r.resolution != nil {
		return *r.resolution, nil
	}
	res, err := r.b.cfg.Upstream.Resolve(ctx)
	if err != nil {
		return res, err
	}
	r.resolution = &res
	r.latest = res.Latest
	return res, nil
}

// latestBuild returns the newest served build after a probe in this run.
func (r *offlineRun) latestBuild(ctx context.Context) (string, error) {
	if r.latest != "" {
		return r.latest, nil
	}
	b, err := r.b.cfg.Upstream.Latest(ctx)
	if err != nil {
		return "", err
	}
	r.latest = b
	return b, nil
}

// upstreamSource returns the source a unit downloads from under rule
// (see offlineBuildRule).
func (r *offlineRun) upstreamSource(ctx context.Context, rule offlineBuildRule) (*offlinemap.Source, error) {
	if r.upstreamErr != nil {
		return nil, r.upstreamErr
	}
	st := &r.plan.state
	switch rule {
	case offlineFromLatest:
		for range 2 { // a build gone between the probe and the open: probe again once
			build, err := r.latestBuild(ctx)
			if err != nil {
				return nil, err
			}
			src, err := r.open(ctx, build)
			if !errors.Is(err, offlinemap.ErrBuildGone) {
				return src, err
			}
		}
		return nil, fmt.Errorf("%w: newest build went away twice", offlinemap.ErrBuildGone)
	case offlineFromMove:
		if st.TargetBuild != nil {
			src, err := r.open(ctx, *st.TargetBuild)
			if !errors.Is(err, offlinemap.ErrBuildGone) {
				return src, err
			}
		}
		// The target expired: the remaining cells of the move take
		// the newly resolved build; move_since stays, so cells moved
		// already are not moved again.
		res, err := r.resolve(ctx)
		if err != nil {
			return nil, err
		}
		src, err := r.open(ctx, res.Build)
		if err != nil {
			return nil, err
		}
		if err := r.setTarget(ctx, src); err != nil {
			return nil, err
		}
		return src, nil
	default:
		if st.TargetBuild != nil {
			src, err := r.open(ctx, *st.TargetBuild)
			if !errors.Is(err, offlinemap.ErrBuildGone) {
				return src, err
			}
		}
		res, err := r.resolve(ctx)
		if err != nil {
			return nil, err
		}
		return r.open(ctx, res.Build)
	}
}

// setTarget makes src the target of the running move.
func (r *offlineRun) setTarget(ctx context.Context, src *offlinemap.Source) error {
	st := &r.plan.state
	build, schema := src.Build(), src.Schema().Raw
	tag, err := r.db.Exec(ctx, `
		UPDATE geo_offline_state SET target_build = $1, target_schema = $2, updated_at = now()
		 WHERE move_since IS NOT DISTINCT FROM $3
		   AND EXISTS (SELECT 1 FROM background_jobs WHERE id = $4::uuid AND status = 'running')`,
		build, schema, st.MoveSince, r.jobID)
	if err != nil {
		return fmt.Errorf("set offline map target: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errOfflineFenced
	}
	slog.Info("geodata: offline map move target re-resolved", "old", derefString(st.TargetBuild), "new", build)
	st.TargetBuild, st.TargetSchema = &build, &schema
	return nil
}

// startMove starts a move when a trigger applies: target = the
// resolved build, move_since = now. A move that cannot resolve a usable
// build does not start; the trigger is evaluated again by the next run.
func (r *offlineRun) startMove(ctx context.Context) error {
	trigger := r.plan.moveTrigger(r.b.cfg.Settings.RefreshDays())
	if trigger == "" {
		return nil
	}
	res, err := r.resolve(ctx)
	var src *offlinemap.Source
	if err == nil {
		src, err = r.open(ctx, res.Build)
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if isUpstreamGiveUp(err) {
			r.upstreamErr = err
		}
		slog.Warn("geodata: offline map move not started: no usable build", "trigger", trigger, "error", err)
		return nil
	}
	st := &r.plan.state
	var since time.Time
	err = r.db.QueryRow(ctx, `
		UPDATE geo_offline_state
		   SET target_build = $1, target_schema = $2, move_since = clock_timestamp(), updated_at = now()
		 WHERE EXISTS (SELECT 1 FROM background_jobs WHERE id = $3::uuid AND status = 'running')
		RETURNING move_since`, src.Build(), src.Schema().Raw, r.jobID).Scan(&since)
	if errors.Is(err, pgx.ErrNoRows) {
		return errOfflineFenced
	}
	if err != nil {
		return fmt.Errorf("start offline map move: %w", err)
	}
	build, schema := src.Build(), src.Schema().Raw
	st.TargetBuild, st.TargetSchema, st.MoveSince = &build, &schema, &since
	slog.Info("geodata: offline map move started", "trigger", trigger, "target", build)
	return nil
}

// storeError marks a failure of the store or the scratch directory.
type storeError struct{ err error }

func (e *storeError) Error() string { return e.err.Error() }

func (e *storeError) Unwrap() error { return e.err }

// isUpstreamGiveUp reports an upstream failure after which the run sends
// no further requests: the backoff gave up, or no build is served.
func isUpstreamGiveUp(err error) bool {
	return errors.Is(err, offlinemap.ErrUpstreamUnavailable) || errors.Is(err, offlinemap.ErrNoBuild)
}

// failureCode maps a unit's error to its cell code. upstream tells whether
// the unit read from the upstream host.
func failureCode(err error, upstream bool) (string, map[string]any) {
	var mismatch *offlinemap.SchemaMismatchError
	var pathErr *fs.PathError
	switch {
	case errors.As(err, &mismatch):
		return CodeSchemaMismatch, map[string]any{"version": mismatch.Version.Raw, "supported": mismatch.Supported}
	case errors.Is(err, offlinemap.ErrSchemaMismatch):
		return CodeSchemaMismatch, nil
	case errors.Is(err, offlinemap.ErrBuildGone):
		return CodeUpstreamBuildGone, nil
	case isUpstreamGiveUp(err):
		return CodeUpstreamUnavailable, nil
	case errors.Is(err, offlinemap.ErrVerifyFailed):
		return CodeVerifyFailed, nil
	}
	if _, ok := errors.AsType[*storeError](err); ok || errors.As(err, &pathErr) || errors.Is(err, syscall.ENOSPC) {
		return CodeStoreFailed, nil
	}
	if upstream {
		return CodeUpstreamUnavailable, nil
	}
	return CodeStoreFailed, nil
}

// failOrStop records a unit's error: the stop path when the run's context
// ended, else the cell's failure code. limit is the unit's time limit (for
// the timeout record).
func (r *offlineRun) failOrStop(ctx context.Context, cell string, err error, upstream bool, limit time.Duration) error {
	if ctx.Err() != nil {
		return r.stop(ctx, cell, limit)
	}
	code, params := failureCode(err, upstream)
	if code == CodeUpstreamUnavailable {
		// The backoff gave up: no further requests in this run.
		r.upstreamErr = err
	}
	return r.fail(ctx, cell, code, params, err)
}

// fail records a cell's own failure; the run goes on with the next cell.
// The old key stays served.
func (r *offlineRun) fail(ctx context.Context, cell, code string, params map[string]any, cause error) error {
	now := r.b.cfg.Now().UTC()
	info := ErrorInfo{Code: code, Params: params, At: &now}
	if cause != nil {
		msg := cause.Error()
		if len(msg) > offlineErrorMessageMax {
			msg = msg[:offlineErrorMessageMax]
		}
		info.Message = msg
	}
	if err := r.recordError(ctx, cell, info); err != nil {
		return err
	}
	r.failed++
	slog.Warn("geodata: offline map cell failed", "cell", cell, "code", code, "error", cause)
	return nil
}

// recordError writes info, with the inputs of the unit in progress, on
// the claimed cell and releases it.
func (r *offlineRun) recordError(ctx context.Context, cell string, info ErrorInfo) error {
	raw, err := marshalJSON(offlineCellError{ErrorInfo: info, Inputs: r.unitRefs}, "null")
	if err != nil {
		return err
	}
	if _, err := r.db.Exec(ctx, `
		UPDATE geo_offline_cells
		   SET error = $3::jsonb,
		       next_attempt_at = CASE WHEN $4 THEN now() + make_interval(secs => $5) END,
		       working_job_id = NULL, updated_at = now()
		 WHERE cell = $1 AND working_job_id = $2::uuid`,
		cell, r.jobID, string(raw), retriesAfterDelay(info.Code), offlineRetryDelay.Seconds()); err != nil {
		return fmt.Errorf("record offline map cell %s: %w", cell, err)
	}
	return nil
}

// stop records the cell in progress when the run's context ended, on a
// context that is not cancelled, and returns the stop cause:
// timeout and disk_low wait for a decision, a cancellation retries after a
// day, an orderly shutdown only releases the cell, a lost ownership writes
// nothing (the run's end releases it).
func (r *offlineRun) stop(ctx context.Context, cell string, limit time.Duration) error {
	cause := context.Cause(ctx)
	if cause == nil {
		cause = ctx.Err()
	}
	if errors.Is(cause, tasks.ErrCauseOwnershipLost) {
		return cause
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	now := r.b.cfg.Now().UTC()
	var info *ErrorInfo
	switch {
	case errors.Is(cause, tasks.ErrCauseTimeout):
		info = &ErrorInfo{Code: CodeTimeout, At: &now}
		if limit > 0 {
			info.Params = map[string]any{"limit_seconds": int64(limit.Seconds())}
		}
	case errors.Is(cause, tasks.ErrCauseDiskLow):
		info = &ErrorInfo{Code: CodeDiskLow, At: &now}
		var low interface{ FreeBytes() int64 }
		if errors.As(cause, &low) {
			info.Params = map[string]any{"free_bytes": low.FreeBytes()}
		}
	case errors.Is(cause, tasks.ErrCauseCancelled):
		info = &ErrorInfo{Code: CodeCancelled, At: &now}
	}
	var err error
	if info == nil {
		err = r.release(rctx, cell)
	} else {
		err = r.recordError(rctx, cell, *info)
	}
	if err != nil {
		slog.Warn("geodata: offline map: recording the stopped cell failed; the run's end releases it",
			"cell", cell, "error", err)
	}
	slog.Info("geodata: offline map run stopped", "cell", cell, "cause", cause)
	return cause
}

// measure updates the measured upstream throughput (moving average) after
// a download.
func (r *offlineRun) measure(ctx context.Context, n int64, d time.Duration) {
	minBytes := int64(offlineMeasureMinBytes)
	if r.b.measureMinBytes > 0 {
		minBytes = r.b.measureMinBytes
	}
	if n < minBytes || d <= 0 {
		return
	}
	bps := float64(n) / d.Seconds()
	var v float64
	// $1 is typed once: the two branches would deduce different types.
	if err := r.db.QueryRow(ctx, `
		UPDATE geo_offline_state
		   SET bytes_per_second = CASE WHEN bytes_per_second IS NULL OR bytes_per_second <= 0 THEN $1::float8
		                               ELSE 0.7 * bytes_per_second + 0.3 * $1::float8 END
		RETURNING bytes_per_second`, bps).Scan(&v); err != nil {
		slog.Warn("geodata: offline map: recording the throughput failed", "error", err)
		return
	}
	r.plan.state.BytesPerSecond = &v
}

// downloadedBytes returns the bytes the run read from the upstream: every
// build it opened, header and directories included, failed units too.
func (r *offlineRun) downloadedBytes() int64 {
	var n int64
	for _, s := range r.opened {
		n += s.BytesRead()
	}
	return n
}

// recordMetadata stores the run's figures in the metadata of its job while
// it runs: downloaded_bytes (read from the upstream), budget_bytes (the
// download budget, 0 = no bound), budget_spent_bytes (the downloads of the
// budgeted work), cells_built (published cells, the overview not counted)
// and overview_built. It is written after each publish, so that a run that
// ends abruptly keeps the figures of its published cells, and once more at
// the end of the run. A failure is only logged; a stopped run leaves it
// to the end.
func (r *offlineRun) recordMetadata(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	meta, err := json.Marshal(map[string]any{
		"downloaded_bytes":   r.downloadedBytes(),
		"budget_bytes":       r.budget,
		"budget_spent_bytes": r.budgetedDownloaded,
		"cells_built":        r.cellsBuilt,
		"overview_built":     r.overviewBuilt,
	})
	if err == nil {
		_, err = r.db.Exec(ctx, `
			UPDATE background_jobs SET metadata = COALESCE(metadata, '{}'::jsonb) || $2::jsonb
			 WHERE id = $1::uuid AND status = 'running'`, r.jobID, string(meta))
	}
	if err != nil {
		slog.Warn("geodata: offline map: recording the run's figures failed", "error", err)
	}
}

// persistLatest stores the newest served build the upstream client knows,
// so a fresh process need not walk the days again within an hour.
func (r *offlineRun) persistLatest(ctx context.Context) {
	build, at, ok := r.b.cfg.Upstream.LatestKnown()
	if !ok {
		return
	}
	if _, err := r.db.Exec(ctx, `
		UPDATE geo_offline_state SET latest_build = $1, latest_checked_at = $2, updated_at = now()
		 WHERE latest_checked_at IS NULL OR latest_checked_at < $2`, build, at); err != nil {
		slog.Warn("geodata: offline map: storing the newest build failed", "error", err)
	}
}

// finishMove clears the move's fields when no cell is left that an
// automatic run may build for it. An admin request made after
// the move started stays: it starts the next move.
func (r *offlineRun) finishMove(ctx context.Context) error {
	since := r.plan.state.MoveSince
	if since == nil {
		return nil
	}
	rows, err := loadOfflineCells(ctx, r.db)
	if err != nil {
		return err
	}
	after := *r.plan
	after.rows = rows
	if after.moveOpen() {
		return nil
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE geo_offline_state
		   SET move_since = NULL,
		       move_requested_at = CASE WHEN move_requested_at > move_since THEN move_requested_at END,
		       updated_at = now()
		 WHERE move_since = $1
		   AND EXISTS (SELECT 1 FROM background_jobs WHERE id = $2::uuid AND status = 'running')`, *since, r.jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		slog.Info("geodata: offline map move ended", "target", derefString(r.plan.state.TargetBuild))
		r.plan.state.MoveSince = nil
	}
	return nil
}

// cleanup is step 1 of a run: scratch files of runs that are not running,
// the garbage past its grace, and store objects no row names.
func (r *offlineRun) cleanup(ctx context.Context) {
	r.cleanScratch(ctx)
	r.gc(ctx)
	r.sweepOrphans(ctx)
}

// cleanScratch deletes the temp files of runs that are not running and
// write probe files left for an hour.
func (r *offlineRun) cleanScratch(ctx context.Context) {
	dir := r.b.cfg.ScratchDir
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("geodata: offline map: reading the scratch directory failed", "error", err)
		}
		return
	}
	now := r.b.cfg.Now()
	files := map[string][]string{} // job id -> temp file names
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(name, ".probe-") {
			if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > offlineProbeFileAge {
				_ = os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		_, job, ok := offlinemap.ParseTempFileName(name)
		if !ok {
			continue
		}
		if _, ok := files[job]; !ok {
			if _, err := uuid.Parse(job); err == nil {
				ids = append(ids, job)
			}
		}
		files[job] = append(files[job], name)
	}
	if len(files) == 0 {
		return
	}
	running := map[string]bool{}
	if len(ids) > 0 {
		rows, err := r.db.Query(ctx, `
			SELECT id::text FROM background_jobs WHERE id = ANY ($1::uuid[]) AND status = 'running'`, ids)
		if err != nil {
			slog.Warn("geodata: offline map: reading running jobs failed", "error", err)
			return
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err == nil {
				running[id] = true
			}
		}
		rows.Close()
		if rows.Err() != nil {
			slog.Warn("geodata: offline map: reading running jobs failed", "error", rows.Err())
			return
		}
	}
	for job, names := range files {
		if running[job] {
			continue
		}
		for _, name := range names {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("geodata: offline map: deleting a scratch file failed", "file", name, "error", err)
			}
		}
	}
}

// gc deletes the superseded archives past their grace: the store object
// first, then the row.
func (r *offlineRun) gc(ctx context.Context) {
	rows, err := r.db.Query(ctx, `
		SELECT key FROM geo_offline_garbage
		 WHERE superseded_at < now() - make_interval(secs => $1) ORDER BY superseded_at, key`,
		OfflineGarbageGrace.Seconds())
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: reading the garbage failed", "error", err)
		}
		return
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err == nil {
			keys = append(keys, k)
		}
	}
	rows.Close()
	for _, k := range keys {
		if err := r.b.cfg.Store.Delete(ctx, k); err != nil {
			if ctx.Err() == nil {
				slog.Warn("geodata: offline map: deleting a superseded archive failed", "key", k, "error", err)
			}
			continue
		}
		if _, err := r.db.Exec(ctx, `DELETE FROM geo_offline_garbage WHERE key = $1`, k); err != nil {
			if ctx.Err() == nil {
				slog.Warn("geodata: offline map: deleting a garbage row failed", "key", k, "error", err)
			}
		}
	}
}

// sweepOrphans deletes store objects older than an hour that neither a
// cell nor a garbage row names (a crash or a fenced run between upload and
// commit).
func (r *offlineRun) sweepOrphans(ctx context.Context) {
	cfg := r.b.cfg
	objs, err := cfg.Store.List(ctx, "")
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: listing the store failed", "error", err)
		}
		return
	}
	if len(objs) == 0 {
		return
	}
	// Read after the listing: an object listed was published before.
	rows, err := r.db.Query(ctx, `
		SELECT key FROM geo_offline_cells WHERE key IS NOT NULL
		UNION SELECT key FROM geo_offline_garbage`)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: reading the published keys failed", "error", err)
		}
		return
	}
	known := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err == nil {
			known[k] = true
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return
	}
	cutoff := cfg.Now().Add(-offlineOrphanAge)
	for _, o := range objs {
		if known[o.Key] || !o.ModTime.Before(cutoff) {
			continue
		}
		if err := cfg.Store.Delete(ctx, o.Key); err != nil {
			slog.Warn("geodata: offline map: deleting an orphaned object failed", "key", o.Key, "error", err)
			continue
		}
		slog.Info("geodata: offline map: orphaned object deleted", "key", o.Key)
	}
}

// waitForGarbage waits, when superseded archives inside their grace remain,
// until the youngest expires (at most the grace) and collects again, so no
// superseded archive outlives the run by more than its grace.
func (r *offlineRun) waitForGarbage(ctx context.Context) {
	var left *float64
	if err := r.db.QueryRow(ctx, `
		SELECT EXTRACT(EPOCH FROM max(superseded_at) + make_interval(secs => $1) - now())::float8
		  FROM geo_offline_garbage`, OfflineGarbageGrace.Seconds()).Scan(&left); err != nil {
		if ctx.Err() == nil {
			slog.Warn("geodata: offline map: reading the garbage failed", "error", err)
		}
		return
	}
	if left == nil || *left <= 0 {
		return
	}
	d := min(time.Duration(*left*float64(time.Second))+time.Second, OfflineGarbageGrace)
	r.rep.BeginUnit("garbage", r.unitLimit(0))
	if err := r.b.cfg.Sleep(ctx, d); err != nil {
		return
	}
	r.gc(ctx)
}
