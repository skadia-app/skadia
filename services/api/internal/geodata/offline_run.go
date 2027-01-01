package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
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
	// MessageOfflineSourceUnavailable: the source was not reachable or had
	// no usable build, and requested parts of the map are missing or out of
	// date because of it; the next run tries again. Params: open (these
	// parts), failed (cells that failed for another reason).
	MessageOfflineSourceUnavailable = "geodata.errors.offline_source_unavailable"
	// MessageOfflineFormatUnsupported: the same because the source's build
	// has a later tile schema than this version renders.
	MessageOfflineFormatUnsupported = "geodata.errors.offline_format_unsupported"
	// MessageOfflineMoveUnavailable and MessageOfflineMoveUnsupported are the
	// notes of a run that had no open parts: only the move to a newer build
	// did not start, the published map stays usable.
	MessageOfflineMoveUnavailable = "geodata.offline.move_unavailable"
	MessageOfflineMoveUnsupported = "geodata.offline.move_unsupported"
)

// Run brings the offline map to the desired set: clean-up, the
// work list, one unit of work per cell, then the end of a move, the hooks
// and the garbage of the run. When cells failed it ends with
// MessageOfflineCellsFailed; when requested parts stay open because the
// source was not usable, with MessageOfflineSourceUnavailable or
// MessageOfflineFormatUnsupported.
func (b *OfflineBuilder) Run(ctx context.Context, rc tasks.RunContext) error {
	rep := rc.Reporter
	if rep == nil {
		rep = reconcileNopReporter{}
	}
	err := b.run(ctx, rc, rep)
	if err != nil && ctx.Err() == nil {
		if s, ok := errors.AsType[*offlineSourceError](err); ok {
			code := MessageOfflineSourceUnavailable
			if newerSchema(s.cause) {
				code = MessageOfflineFormatUnsupported
			}
			rep.SetMessage(code, map[string]any{"open": s.open, "failed": s.failed})
		} else if f, ok := errors.AsType[*offlineCellsFailedError](err); ok {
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
	moveErr     error // why a due move did not start
	// sourceCause is why the source was not usable for a move or a unit
	// (noteSourceErr); otherFailed are the cells that failed for another
	// reason.
	sourceCause error
	otherFailed []string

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
	}
	open, failed, err := r.openParts(ctx)
	switch {
	case err != nil:
		return err
	case open > 0:
		return &offlineSourceError{open: open, failed: failed, cause: r.sourceCause}
	case r.failed > 0:
		return &offlineCellsFailedError{failed: r.failed, total: r.total}
	}
	switch {
	case newerSchema(r.moveErr):
		rep.SetMessage(MessageOfflineMoveUnsupported, nil)
	case r.moveErr != nil:
		rep.SetMessage(MessageOfflineMoveUnavailable, nil)
	case r.total > 0:
		rep.SetMessage("", nil)
	}
	return nil
}

// openParts looks at the requested parts that are missing or out of date at the
// end of a run. open counts those the source is to blame for: they failed
// because of it, in this run or in an earlier one whose retry time an automatic
// run waits for, or this run left them because of it. failed counts the cells
// with another failure, among them those that wait for a decision. Work for a
// newer build or an app update is no open part: the published cells stay valid.
func (r *offlineRun) openParts(ctx context.Context) (open, failed int, err error) {
	rows, err := loadOfflineCells(ctx, r.db)
	if err != nil {
		return 0, 0, err
	}
	failed = len(r.otherFailed)
	for _, w := range newOfflinePlan(r.plan.desired, r.plan.state, rows, false).workList() {
		if w.kind != offlineChange && (w.kind != offlineOverview || w.rowKey != nil) {
			continue
		}
		cell := w.target.String()
		stored := rows[cell]
		switch {
		case stored != nil && stored.Err != nil && isSourceCode(stored.Err.Code):
			r.noteSourceErr(storedSourceErr(stored.Err))
			open++
		case stored != nil && stored.Err != nil:
			if !slices.Contains(r.otherFailed, cell) {
				failed++
			}
		case r.sourceCause != nil:
			open++
		}
	}
	return open, failed, nil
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
		_, err = r.b.cfg.Jobs.Exec(dbaccount.System(ctx, dbaccount.Jobs), `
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
