package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ApplyActivityTotals runs ApplyActivityTotalsTx in its own transaction
// holding the activity's stream lock, then AfterTotalsChange.
func (db *DB) ApplyActivityTotals(ctx context.Context, activityID string, opt TotalsOptions) (TotalsChange, error) {
	var ch TotalsChange
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		ch, err = db.ApplyActivityTotalsTx(ctx, tx, activityID, opt)
		return err
	})
	if err != nil {
		if !opt.Recording.requestedAt.IsZero() {
			db.resumeRecordingRecheck(ctx, activityID, opt.Recording.requestedAt)
		}
		return TotalsChange{}, err
	}
	if err := db.AfterTotalsChange(ctx, ch); err != nil {
		return ch, err
	}
	return ch, nil
}

// AfterTotalsChange refreshes what depends on the effective totals of an
// activity once the transaction that changed them has committed: gear
// usage, the user's analytics cache and, for a multisport child, the
// parent's aggregate. When the change queued the stream-only recompute it
// inserts the user's stream_recompute job and wakes the lease runner (or
// leaves the row to the running job). It does nothing of this when no
// effective value changed.
//
// When the activity's sibling inputs changed (ch.GroupInputChanged), it
// queues a re-check of the other members of its recording groups, in a
// transaction of its own, and starts it (recheckGroupPeers).
//
// No step here notifies the user. A gear notifier added to this path (a
// gear reminder by push or e-mail) must skip changes with ch.Bulk: a batch
// re-check would otherwise send one message per re-checked activity.
func (db *DB) AfterTotalsChange(ctx context.Context, ch TotalsChange) error {
	if ch.EffectiveChanged {
		if err := db.afterEffectiveTotalsChange(ctx, ch); err != nil {
			return err
		}
	}
	if ch.GroupInputChanged {
		return db.recheckGroupPeers(ctx, ch.ActivityID, ch.Bulk)
	}
	return nil
}

type deferredParentMetricsKey struct{}

// WithDeferredParentMetrics scopes a recording import to one parent. Child
// writes can reach AfterTotalsChange through several enrichment paths. Only
// the recording importer can aggregate once all legs are ready and it has
// registered the parent's gear under its own post-process lock.
func WithDeferredParentMetrics(ctx context.Context, parentID string) context.Context {
	return context.WithValue(ctx, deferredParentMetricsKey{}, parentID)
}

// afterEffectiveTotalsChange runs the steps of AfterTotalsChange that
// follow an effective change.
func (db *DB) afterEffectiveTotalsChange(ctx context.Context, ch TotalsChange) error {
	if ch.RecomputeQueued && (skipStreamRecomputeJobInsert == nil || !skipStreamRecomputeJobInsert()) {
		started, err := db.InsertStreamRecomputeJob(ctx, ch.UserID)
		if err != nil {
			return err
		}
		if started {
			// A running job drains the new row without a wake-up.
			db.wakeLeaseJobRunner(ch.UserID)
		}
	}
	if _, err := db.RefreshGearUsageForActivityMetricChange(ctx, ch.ActivityID, ch.UserID); err != nil {
		return fmt.Errorf("refresh gear usage: %w", err)
	}
	if err := db.InvalidateAnalyticsCache(ctx, ch.UserID); err != nil {
		return fmt.Errorf("invalidate analytics cache: %w", err)
	}
	if ch.ParentID != "" && ctx.Value(deferredParentMetricsKey{}) != ch.ParentID {
		if _, err := db.AggregateParentMetrics(ctx, ch.ParentID); err != nil {
			return fmt.Errorf("aggregate parent metrics: %w", err)
		}
	}
	return nil
}

// ApplyActivityTotalsTx is the single write path of the governed totals
// (distance_m, elevation_gain_m, elevation_loss_m, moving_time_s,
// avg_speed_ms, max_speed_ms) and their source mirrors (distance_source,
// elevation_source). It stores the file values, runs the plausibility check
// (through the check cache), applies opt.UserDecision, selects the
// effective source per metric and writes the effective values and the
// decision rows.
//
// Lock order: the activity's stream lock (re-entrant within tx, so a
// caller already holding it is fine), then the decision rows, then the
// activity row. tx must not be used to call pool helpers that take the
// stream lock again. Multisport parents are left unchanged;
// AggregateParentMetrics owns their totals. Call AfterTotalsChange after
// the commit.
func (db *DB) ApplyActivityTotalsTx(ctx context.Context, tx pgx.Tx, activityID string, opt TotalsOptions) (TotalsChange, error) {
	if opt.ExistingOnly {
		if opt.File != nil {
			return TotalsChange{}, errors.New("apply activity totals: ExistingOnly cannot carry file values")
		}
		// Lock order as below: the stream lock first. Every writer of
		// decision rows holds it, so the answer stays valid for this tx.
		if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
			return TotalsChange{}, err
		}
		var exists bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM activity_value_decisions WHERE activity_id = $1)`,
			activityID).Scan(&exists); err != nil {
			return TotalsChange{}, fmt.Errorf("apply activity totals: check decision rows: %w", err)
		}
		if !exists {
			return TotalsChange{}, nil
		}
	}
	ch := TotalsChange{ActivityID: activityID, Bulk: opt.Bulk}
	p, err := prepareActivityTotalsTx(ctx, tx, activityID, opt, prepareWrite)
	if err != nil {
		return ch, err
	}
	ch.UserID, ch.ParentID = p.Act.UserID, p.Act.ParentID
	// Enqueuing derived results below advances requested_at. Retire only
	// the recording request we checked before that change, in this transaction.
	if !opt.Recording.requestedAt.IsZero() {
		if err := finishValueRecheckTx(ctx, tx, activityID, opt.Recording.requestedAt); err != nil {
			return ch, err
		}
	}
	if p.Act.IsParent {
		return ch, nil
	}
	st, plan := p.State, p.Plan
	if err := writeTotalsColumns(ctx, tx, activityID, st.Columns, plan.Columns); err != nil {
		return ch, err
	}
	now := time.Now().UTC()
	for _, m := range valueMetrics {
		r := st.newRow(m, plan.Metrics[m], p.Checked, now)
		if err := writeValueRow(ctx, tx, activityID, p.Act.UserID, m, st.Rows[m], r); err != nil {
			return ch, err
		}
		if m == valuecheck.MetricElevation {
			ch.GroupInputChanged = opt.AltitudeRewritten ||
				siblingInputChanged(st.Rows[m], r, st.Columns.ElevationSource, plan.Columns.ElevationSource)
		}
	}
	ch.Metrics = changedMetrics(st.Columns, plan.Columns)
	ch.EffectiveChanged = len(ch.Metrics) > 0 || opt.AltitudeRewritten
	ch.Decisions = decisionCounts(st, plan)
	// Every governed metric feeds derived results (distance and speeds
	// everything, moving time the load, elevation the grades), and so does
	// a rewritten altitude, so any effective change enqueues the
	// recompute, in tx: the pending work commits or rolls back with the
	// change.
	if ch.EffectiveChanged && !opt.DerivedFollows {
		if err := enqueueDerivedRecomputeTx(ctx, tx, activityID, p.Act.UserID, opt.Bulk); err != nil {
			return ch, err
		}
		ch.RecomputeQueued = true
	}
	return ch, nil
}

// siblingInputChanged reports whether a write of the elevation row (old to
// r) and of the elevation_source mirror (oldSource to newSource) changes
// what the activity's recording-group peers read of it as a sibling
// (loadValueCheckSiblingKeys): the file values with their origin, and
// whether the stored altitude is elevation model altitude. A first row
// counts as a change: without one the peers read the activity's columns.
func siblingInputChanged(old, r valueRow, oldSource, newSource string) bool {
	return !old.Exists ||
		!floatPtrEqual(old.FileValue, r.FileValue) || !floatPtrEqual(old.FileLossValue, r.FileLossValue) ||
		old.FileOrigin != r.FileOrigin || (oldSource == "dem") != (newSource == "dem")
}

// preparedTotals is the outcome of prepareActivityTotalsTx: the stored
// state and the plan derived from it.
type preparedTotals struct {
	Act   totalsActivity
	State totalsState
	Plan  totalsPlan
	// Checked: the plan rests on a check result (not SkipCheck).
	Checked bool
	// Result is the check result the plan rests on (nil with SkipCheck).
	Result *valuecheck.Result
	// Settings and Policy are the user's settings and the recording
	// device's rules the plan used.
	Settings totalsSettings
	Policy   map[valuecheck.Metric]valuecheck.DevicePolicy
}

// prepareMode says how prepareActivityTotalsTx reads.
type prepareMode int

const (
	// prepareWrite: the write path. Takes the stream lock and the row
	// locks and stores a computed check result in the cache.
	prepareWrite prepareMode = iota
	// preparePreview: reads only, no locks and no cache write, so a READ
	// ONLY transaction works (PlanActivityTotalsTx, whose callers may run
	// it in one).
	preparePreview
	// prepareRead: the detail read path. No locks; a computed
	// check result is stored in the cache best effort (regenerable data,
	// see storeValueCheckBestEffort). The maximum speed of a non-file
	// distance comes from the result's speed summary; the stored stream is
	// not read for a cached result without one, so the planned maximum
	// speed then keeps the column.
	prepareRead
	// prepareDryRun: the dry run of the value_check job
	// (PreviewActivityTotals). Like preparePreview no locks and no
	// decision, column, review state, transition or queue write; a
	// computed check result, also one completed with the speed summary
	// from the stream, is stored in the cache best effort
	// (storeValueCheckBestEffort), so the transaction must be read-write.
	// The real run after a preview then reads no stream again.
	prepareDryRun
)

// prepareActivityTotalsTx reads the stored state of an activity, runs the
// check and plans the totals without writing them; mode decides about
// locks and the cache (prepareMode). A multisport parent returns with
// Act.IsParent and no plan.
func prepareActivityTotalsTx(ctx context.Context, tx pgx.Tx, activityID string, opt TotalsOptions, mode prepareMode) (preparedTotals, error) {
	var p preparedTotals
	lock := mode == prepareWrite
	if opt.SkipCheck && opt.DEMStream != DEMStreamUnchanged {
		return p, errors.New("apply activity totals: DEMStream needs the check")
	}
	if lock {
		if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
			return p, err
		}
	}
	rows, err := loadValueRows(ctx, tx, activityID, lock)
	if err != nil {
		return p, err
	}
	act, err := loadTotalsActivity(ctx, tx, activityID, lock)
	if err != nil {
		return p, err
	}
	p.Act = act
	if act.IsParent {
		return p, nil
	}
	settings, err := loadTotalsSettings(ctx, tx, act.UserID)
	if err != nil {
		return p, err
	}
	policy, err := loadDevicePolicies(ctx, tx, act.RecordingDeviceID)
	if err != nil {
		return p, err
	}

	st := newTotalsState(rows, act)
	st.File.mergeFile(opt.File, opt.FillMissingOnly, act.defaultOrigins())
	if opt.ReplacedFile {
		st.dropAutomaticDecisions()
	}
	st.UserDecision = opt.UserDecision
	st.DEMStream = opt.DEMStream

	var res *valuecheck.Result
	if !opt.SkipCheck {
		r, err := valueCheckResult(ctx, tx, activityID, act.UserID, st.File.checkFile(), st.altitudeIsDEM(), mode)
		if err != nil {
			return p, err
		}
		res = &r
	}

	plan, err := planActivityTotals(st, res, policy, settings)
	if err != nil {
		return p, err
	}
	if plan.NeedsStream && mode != prepareRead {
		// A cached result from before the speed summary: derive the
		// summary from the stream once and, on the write path and best
		// effort in a dry run, store the completed result under the same
		// input hash.
		ci, k, err := LoadValueCheckInputTx(ctx, tx, activityID, st.File.checkFile(), st.altitudeIsDEM())
		if err != nil {
			return p, err
		}
		r := *res
		r.Speeds = valuecheck.SummariseSpeeds(ci.Input, ci.AltitudeIsDEM)
		res = &r
		switch mode {
		case prepareWrite:
			if err := (PgValueCheckCache{}).Put(ctx, tx, activityID, act.UserID, k.Hash(), r); err != nil {
				return p, err
			}
		case prepareDryRun:
			storeValueCheckBestEffort(ctx, tx, PgValueCheckCache{}, activityID, act.UserID, k.Hash(), r)
		}
		if plan, err = planActivityTotals(st, res, policy, settings); err != nil {
			return p, err
		}
	}
	p.State, p.Plan, p.Checked, p.Result = st, plan, res != nil, res
	p.Settings, p.Policy = settings, policy
	return p, nil
}
