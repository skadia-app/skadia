package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Errors of ApplyActivityTotals for a user decision.
var (
	// ErrValueDecisionVersion: UserDecision.IfVersion does not match the
	// stored version of the metric's decision row.
	ErrValueDecisionVersion = errors.New("value decision version mismatch")
	// ErrInvalidValueDecision: the metric, the source or the source
	// activity of a user decision do not fit together.
	ErrInvalidValueDecision = errors.New("invalid value decision")
	// ErrValueSourceUnavailable: the checked activity offers no candidate
	// for the requested source.
	ErrValueSourceUnavailable = errors.New("value decision source unavailable")
	// ErrValueNothingToRevert: UserDecision.Revert on a metric without an
	// automatic decision that can be taken back (none, the user's own, a
	// device rule's, an availability fallback, or a file value that is not
	// known).
	ErrValueNothingToRevert = errors.New("value decision has no automatic correction to revert")
)

// Reason codes and parameters stored by ApplyActivityTotals next to the
// check's rule codes.
const (
	// valueReasonSourceUnavailable: the decided source has no candidate
	// any more; the file value applies until the source returns or the
	// user decides again.
	valueReasonSourceUnavailable = "source_unavailable"
	// valueReasonDEMUnavailable: the elevation decision is dem, but the
	// last stream rewrite could not re-apply the elevation model, so the
	// stored altitude is the recorded one; the file value applies until a
	// later rewrite corrects the altitude again or the user decides again.
	valueReasonDEMUnavailable = "dem_unavailable"
	// valueParamFileElapsedFallback (moving time, value 1): the file
	// moving time is the elapsed time a platform reported for lack of a
	// moving time. It is stored but checked as absent.
	valueParamFileElapsedFallback = "file_elapsed_fallback"
	// valueReasonMigrated / valueParamMigrated (value 1): the decision was
	// carried over from a legacy correction flag by the migration
	// value_plausibility_legacy_sources (reason code migrated). The first
	// check replaces the reason code; the parameter stays while the
	// decision does, so the down migration still finds the row.
	valueReasonMigrated = "migrated"
	valueParamMigrated  = "migrated"
	// valueParamAutoReverted (value 1): the user took back the metric's
	// automatic correction (UserDecision.Revert). The file value applies
	// with the finding as a hint, and no new automatic decision is made
	// while the marker stands. Any decision, a decision of the user and a
	// changed file value drop it.
	valueParamAutoReverted = "auto_reverted"
)

// migrated reports whether the row is a decision carried over from a
// legacy correction flag (valueParamMigrated).
func (r valueRow) migrated() bool {
	return r.ReasonCode == valueReasonMigrated || r.ReasonParams[valueParamMigrated] == 1
}

// isValueFallbackReason reports whether a stored reason code marks an
// availability fallback (the decision stays, the file value applies).
func isValueFallbackReason(code string) bool {
	return code == valueReasonSourceUnavailable || code == valueReasonDEMUnavailable
}

// DEMStreamState tells ApplyActivityTotalsTx what the caller's stream
// rewrite did to the altitude of an activity whose elevation decision is
// dem.
type DEMStreamState int

const (
	// DEMStreamUnchanged: the altitude was not rewritten by the caller; the
	// stored state applies (DEM altitude unless the last rewrite could not
	// re-apply it).
	DEMStreamUnchanged DEMStreamState = iota
	// DEMStreamApplied: the rewrite re-applied the elevation model.
	DEMStreamApplied
	// DEMStreamUncorrected: the rewrite stored the recorded altitude and
	// the elevation model corrected no point; the dem decision falls back
	// to the file value (reason dem_unavailable).
	DEMStreamUncorrected
	// DEMStreamRestored: the caller stored the recorded altitude in this
	// transaction (the switch-back from dem); the altitude is not DEM
	// altitude, whatever the stored decision says.
	DEMStreamRestored
)

// Review states of activity_value_decisions.review_state ("" = NULL).
const (
	valueReviewOpen         = "open"
	valueReviewAcknowledged = "acknowledged"
)

var valueMetrics = []valuecheck.Metric{
	valuecheck.MetricDistance, valuecheck.MetricElevation, valuecheck.MetricMovingTime,
}

// FileTotals are the totals an importer or editor produced for an
// activity: the file values of the governed metrics. A nil value is absent.
// Empty origins are filled by model.TotalsOrigins.OrDefault from the
// activity's original file format; platform-linked importers pass origins
// already defaulted with platformLinked = true.
type FileTotals struct {
	DistanceM, ElevationGainM, ElevationLossM, MovingTimeS, AvgSpeedMS, MaxSpeedMS *float64
	Origins                                                                        model.TotalsOrigins
	// Only, when non-empty, limits the replaced file values to these
	// metrics; the others keep their stored file values. The speeds belong
	// to MetricDistance.
	Only []valuecheck.Metric
}

// SetWindowDistance sets the distance and speeds of an edit window with origin
// edited. All of them are values, also 0 m for a window without movement. Only
// a speed of 0 next to a covered distance says that the points carry none.
func (f *FileTotals) SetWindowDistance(distanceM, avgSpeedMS, maxSpeedMS float64) {
	speed := func(v float64) *float64 {
		if v == 0 && distanceM > 0 {
			return nil
		}
		return &v
	}
	f.DistanceM, f.AvgSpeedMS, f.MaxSpeedMS = &distanceM, speed(avgSpeedMS), speed(maxSpeedMS)
	f.Origins.Distance = model.OriginEdited
}

// finite returns a copy of f whose NaN and ±Inf values are absent, so a
// non-finite parsed total never becomes a stored file value.
func (f *FileTotals) finite() *FileTotals {
	fin := func(v *float64) *float64 {
		if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
			return nil
		}
		return v
	}
	out := *f
	out.DistanceM, out.ElevationGainM, out.ElevationLossM = fin(f.DistanceM), fin(f.ElevationGainM), fin(f.ElevationLossM)
	out.MovingTimeS, out.AvgSpeedMS, out.MaxSpeedMS = fin(f.MovingTimeS), fin(f.AvgSpeedMS), fin(f.MaxSpeedMS)
	return &out
}

// TotalsOptions control one ApplyActivityTotals call.
type TotalsOptions struct {
	// Recording identifies a recheck that this totals pass fulfills.
	Recording RecordingWrite
	// File carries new file values; nil re-evaluates the stored ones.
	File *FileTotals
	// ReplacedFile: File comes from a different file (re-import); auto and
	// device_rule decisions are dropped before the re-evaluation.
	ReplacedFile bool
	// FillMissingOnly: File only fills file values that are not stored.
	FillMissingOnly bool
	// SkipCheck: store file values and keep decisions without running the
	// check (a later call re-evaluates, e.g. after the streams are
	// replaced).
	SkipCheck bool
	// UserDecision sets or clears the user's decision for one metric.
	UserDecision *UserDecision
	// DEMStream reports a stream rewrite of the caller in the same
	// transaction; it matters only while the elevation decision is dem or
	// the call sets it, and needs the check (not SkipCheck). A user
	// decision dem requires DEMStreamApplied (the elevation model rewrite
	// ran in this transaction) or DEMStreamUncorrected (the stored altitude
	// is the recorded one: the decision is stored with the dem_unavailable
	// fallback).
	DEMStream DEMStreamState
	// AltitudeRewritten: the caller rewrote the stored altitude in this
	// transaction. The effective stream changed even when no governed
	// column did, so the call reports an effective change and enqueues the
	// stream-only recompute (unless DerivedFollows).
	AltitudeRewritten bool
	// Bulk marks a call from a batch run over many activities; it is
	// carried into TotalsChange.Bulk.
	Bulk bool
	// ExistingOnly re-evaluates only an activity that already has decision
	// rows: without rows the call does nothing (zero TotalsChange, nil
	// error), so the file values and their origins are never established
	// from the effective columns. Callers use it after a change of a check
	// input (stream rewrite, lift detection); it cannot carry File.
	ExistingOnly bool
	// DerivedFollows: the caller recomputes every result derived from the
	// effective stream itself right after the call (the importer's
	// post-processing), so an effective change does not enqueue the
	// stream-only recompute.
	DerivedFollows bool
}

// UserDecision is an explicit choice of the effective source of a metric.
type UserDecision struct {
	Metric valuecheck.Metric
	Source valuecheck.Source
	// SourceActivityID names the recording-group sibling for SourceGroup.
	SourceActivityID string
	// Clear removes the metric's decision instead; the policy then decides
	// again.
	Clear bool
	// Revert takes back the metric's automatic decision (origin auto)
	// instead: the file value applies, the finding stays as an open hint,
	// and no new automatic decision is made for it (valueParamAutoReverted)
	// until the file value changes or the user or a device rule decides.
	// Without such a decision it fails with ErrValueNothingToRevert.
	Revert bool
	// IfVersion, when set, must equal the stored version of the metric's
	// row (0 without a row), else ErrValueDecisionVersion.
	IfVersion *int
}

// TotalsChange reports what ApplyActivityTotals changed; pass it to
// AfterTotalsChange after the transaction commits.
type TotalsChange struct {
	ActivityID, UserID, ParentID string
	// EffectiveChanged reports a changed recording window or governed value, or that the
	// caller rewrote the stored altitude (TotalsOptions.AltitudeRewritten).
	EffectiveChanged bool
	// Metrics lists the metrics whose governed columns changed (for
	// elevation including the elevation_source mirror).
	Metrics []valuecheck.Metric
	// Bulk: the change comes from a batch run (TotalsOptions.Bulk).
	// Follow-up steps of AfterTotalsChange must not send push or e-mail
	// notifications for it (gear reminders show up in the gear view
	// only). No step on that path sends such notifications today; a step
	// that starts to must honour the flag.
	Bulk bool
	// Decisions counts, per metric, the decisions set or removed and the
	// hints shown by this call compared with the stored rows (nil for a
	// multisport parent).
	Decisions map[valuecheck.Metric]ValueCheckMetricCounts
	// RecomputeQueued: the effective change enqueued the stream-only
	// recompute of the activity's derived results in the same transaction
	// (activity_derived_recompute_queue).
	RecomputeQueued bool
	// GroupInputChanged: what the other members of the activity's
	// recording groups read of it as a sibling changed (elevation file
	// values and their origin, whether the stored altitude is elevation
	// model altitude; see loadValueCheckSiblingKeys). AfterTotalsChange
	// queues their re-check.
	GroupInputChanged bool
}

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
	st.mergeFile(opt.File, opt.FillMissingOnly, act.defaultOrigins())
	if opt.ReplacedFile {
		st.dropAutomaticDecisions()
	}
	st.UserDecision = opt.UserDecision
	st.DEMStream = opt.DEMStream

	var res *valuecheck.Result
	if !opt.SkipCheck {
		r, err := valueCheckResult(ctx, tx, activityID, act.UserID, st.checkFile(), st.altitudeIsDEM(), mode)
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
		ci, k, err := LoadValueCheckInputTx(ctx, tx, activityID, st.checkFile(), st.altitudeIsDEM())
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

// ---------------------------------------------------------------------------
// State
// ---------------------------------------------------------------------------

// valueDecision is a stored decision: the effective source and who chose
// it.
type valueDecision struct {
	Source           valuecheck.Source
	Origin           valuecheck.DecisionOrigin
	SourceActivityID string // group only
	RuleDeviceID     string // device_rule only
}

func (d *valueDecision) equal(o *valueDecision) bool {
	if d == nil || o == nil {
		return d == nil && o == nil
	}
	return *d == *o
}

// valueRow is one activity_value_decisions row.
type valueRow struct {
	Exists       bool
	Decision     *valueDecision
	Verdict      valuecheck.Verdict // "" = NULL
	ReasonCode   string             // "" = NULL
	ReasonParams map[string]float64
	// File values. FileOrigin "" (NULL) means the file value is unknown
	// (a migrated decision whose file value was never read).
	FileValue, FileLossValue, FileAvgSpeedMS, FileMaxSpeedMS *float64
	FileOrigin                                               model.TotalsOrigin
	AppliedValue, AppliedLossValue                           *float64
	AlgorithmVersion                                         *int
	ReviewState                                              string // "" = NULL
	AcknowledgedAt                                           *time.Time
	Version                                                  int
}

// totalsColumns are the governed columns of the activity row.
type totalsColumns struct {
	DistanceM, ElevationGainM, ElevationLossM, MovingTimeS, AvgSpeedMS, MaxSpeedMS *float64
	DistanceSource, ElevationSource                                                string
}

// fileMetric holds the file value(s) of one metric. Origin "" means the
// value is unknown (not absent): the effective column is then left alone
// when the file value applies.
type fileMetric struct {
	Value, Loss *float64
	Origin      model.TotalsOrigin
	// Changed: the file value or origin differs from the stored row.
	Changed bool
}

func (f fileMetric) known() bool { return f.Origin != "" }

// totalsFile holds the file values after merging the stored and the new
// ones.
type totalsFile struct {
	Distance, Elevation, MovingTime fileMetric
	// AvgSpeedMS and MaxSpeedMS belong to the distance file values.
	AvgSpeedMS, MaxSpeedMS *float64
	// MovingTimeIsElapsedFallback: the file moving time is checked as
	// absent.
	MovingTimeIsElapsedFallback bool
}

func (f *totalsFile) metric(m valuecheck.Metric) *fileMetric {
	switch m {
	case valuecheck.MetricDistance:
		return &f.Distance
	case valuecheck.MetricElevation:
		return &f.Elevation
	default:
		return &f.MovingTime
	}
}

// totalsSettings are the user's settings the selection reads.
type totalsSettings struct {
	// AutoCorrection is user_enrichment_settings.enable_value_auto_correction.
	AutoCorrection bool
}

// totalsState is everything planActivityTotals reads besides the check
// result, the device policies and the settings.
type totalsState struct {
	// Rows are the stored decision rows (zero value without a row).
	Rows map[valuecheck.Metric]valueRow
	// Decisions are the decisions in force before the selection: the
	// stored ones, minus the dropped automatic ones of a replaced file.
	Decisions map[valuecheck.Metric]*valueDecision
	File      totalsFile
	// Columns are the stored governed columns.
	Columns           totalsColumns
	RecordingDeviceID string
	UserDecision      *UserDecision
	// DEMStream is TotalsOptions.DEMStream.
	DEMStream DEMStreamState
}

func newTotalsState(rows map[valuecheck.Metric]valueRow, act totalsActivity) totalsState {
	st := totalsState{
		Rows:              rows,
		Decisions:         map[valuecheck.Metric]*valueDecision{},
		Columns:           act.Columns,
		RecordingDeviceID: act.RecordingDeviceID,
	}
	def := act.defaultOrigins()
	c := act.Columns
	// Without a row the columns hold the file values (no decision exists).
	fromRow := func(m valuecheck.Metric, val, loss *float64, origin model.TotalsOrigin) fileMetric {
		r := rows[m]
		if r.Exists {
			return fileMetric{Value: r.FileValue, Loss: r.FileLossValue, Origin: r.FileOrigin}
		}
		return fileMetric{Value: val, Loss: loss, Origin: origin}
	}
	st.File.Distance = fromRow(valuecheck.MetricDistance, c.DistanceM, nil, def.Distance)
	st.File.Elevation = fromRow(valuecheck.MetricElevation, c.ElevationGainM, c.ElevationLossM, def.Elevation)
	st.File.MovingTime = fromRow(valuecheck.MetricMovingTime, c.MovingTimeS, nil, def.MovingTime)
	if r := rows[valuecheck.MetricDistance]; r.Exists {
		st.File.AvgSpeedMS, st.File.MaxSpeedMS = r.FileAvgSpeedMS, r.FileMaxSpeedMS
	} else {
		st.File.AvgSpeedMS, st.File.MaxSpeedMS = c.AvgSpeedMS, c.MaxSpeedMS
	}
	if r := rows[valuecheck.MetricMovingTime]; r.Exists {
		st.File.MovingTimeIsElapsedFallback = r.ReasonParams[valueParamFileElapsedFallback] == 1
	}
	for _, m := range valueMetrics {
		if d := rows[m].Decision; d != nil {
			cp := *d
			st.Decisions[m] = &cp
		}
	}
	return st
}

// mergeFile merges new file values into the state: replace (default) or
// fill only what is not stored. Empty origins come from def; a non-finite
// value counts as absent. Each metric is marked Changed when its file value
// or origin differs afterwards.
func (st *totalsState) mergeFile(f *FileTotals, fillMissing bool, def model.TotalsOrigins) {
	if f == nil {
		return
	}
	f = f.finite()
	o := f.Origins
	if o.Distance == "" {
		o.Distance = def.Distance
	}
	if o.Elevation == "" {
		o.Elevation = def.Elevation
	}
	if o.MovingTime == "" {
		o.MovingTime = def.MovingTime
	}
	// A stored zero counts as missing when filling: older writers stored 0
	// for an absent total, and enrichment has always treated 0 as unset.
	missing := func(p *float64) bool { return p == nil || *p == 0 }
	set := func(dst *fileMetric, val, loss *float64, origin model.TotalsOrigin) {
		before := *dst
		if fillMissing {
			valueMissing := missing(dst.Value)
			if valueMissing && val != nil {
				dst.Value, dst.Origin = val, origin
			}
			if missing(dst.Loss) && loss != nil {
				dst.Loss = loss
				if valueMissing && val == nil {
					dst.Origin = origin
				}
			}
		} else {
			dst.Value, dst.Loss, dst.Origin = val, loss, origin
		}
		dst.Changed = !floatPtrEqual(before.Value, dst.Value) || !floatPtrEqual(before.Loss, dst.Loss) || before.Origin != dst.Origin
	}
	touches := func(m valuecheck.Metric) bool { return len(f.Only) == 0 || slices.Contains(f.Only, m) }
	mtMissing := missing(st.File.MovingTime.Value)
	if touches(valuecheck.MetricDistance) {
		set(&st.File.Distance, f.DistanceM, nil, o.Distance)
	}
	if touches(valuecheck.MetricElevation) {
		set(&st.File.Elevation, f.ElevationGainM, f.ElevationLossM, o.Elevation)
	}
	if touches(valuecheck.MetricMovingTime) {
		set(&st.File.MovingTime, f.MovingTimeS, nil, o.MovingTime)
	}

	if fillMissing {
		if touches(valuecheck.MetricDistance) {
			if missing(st.File.AvgSpeedMS) && f.AvgSpeedMS != nil {
				st.File.AvgSpeedMS = f.AvgSpeedMS
			}
			if missing(st.File.MaxSpeedMS) && f.MaxSpeedMS != nil {
				st.File.MaxSpeedMS = f.MaxSpeedMS
			}
		}
		// The elapsed-time flag follows the moving time it describes.
		if touches(valuecheck.MetricMovingTime) && mtMissing && f.MovingTimeS != nil {
			st.File.MovingTimeIsElapsedFallback = f.Origins.MovingTimeIsElapsedFallback
		}
		return
	}
	if touches(valuecheck.MetricDistance) {
		st.File.AvgSpeedMS, st.File.MaxSpeedMS = f.AvgSpeedMS, f.MaxSpeedMS
	}
	if touches(valuecheck.MetricMovingTime) {
		st.File.MovingTimeIsElapsedFallback = f.Origins.MovingTimeIsElapsedFallback && f.MovingTimeS != nil
	}
}

// dropAutomaticDecisions removes auto and device_rule decisions (a
// replaced file is judged afresh); user decisions stay.
func (st *totalsState) dropAutomaticDecisions() {
	for m, d := range st.Decisions {
		if d != nil && d.Origin != valuecheck.OriginUser {
			delete(st.Decisions, m)
		}
	}
}

// checkFile returns the file values the check judges. A moving time that
// fell back to the elapsed time is passed as absent (verdict unknown). A
// moving time a parser derived or a platform reported is marked
// (valuecheck.FileValues.MovingTimeDerived): equal to the elapsed time, the
// check treats it as absent too. Elevation totals a platform reported
// without the original file are marked (valuecheck.FileValues.
// ElevationPlatform): they raise no elevation hint.
func (st *totalsState) checkFile() valuecheck.FileValues {
	mtOrigin := st.File.MovingTime.Origin
	fv := valuecheck.FileValues{
		DistanceM:         st.File.Distance.Value,
		ElevationGainM:    st.File.Elevation.Value,
		ElevationLossM:    st.File.Elevation.Loss,
		MovingTimeS:       st.File.MovingTime.Value,
		MovingTimeDerived: mtOrigin == model.OriginParserDerived || mtOrigin == model.OriginPlatform,
		ElevationPlatform: st.File.Elevation.Origin == model.OriginPlatform,
	}
	if st.File.MovingTimeIsElapsedFallback {
		fv.MovingTimeS = nil
	}
	return fv
}

// altitudeIsDEM reports whether the stored altitude is DEM altitude: the
// stored elevation decision is dem (the altitude stays DEM until the
// switch-back re-reads the file, even when the user now chooses another
// source), or the user is setting dem together with the elevation model
// rewrite (DEMStreamApplied). A stream rewrite that could not re-apply the
// elevation model stored the recorded altitude: DEMStreamUncorrected now,
// the dem_unavailable fallback of the stored row later, until a rewrite
// applies DEM again. DEMStreamRestored: the caller stored the recorded
// altitude.
func (st *totalsState) altitudeIsDEM() bool {
	if ud := st.UserDecision; ud != nil && ud.Metric == valuecheck.MetricElevation && !ud.Clear && ud.Source == valuecheck.SourceDEM {
		return st.DEMStream == DEMStreamApplied
	}
	d := st.Decisions[valuecheck.MetricElevation]
	if d == nil || d.Source != valuecheck.SourceDEM {
		return false
	}
	switch st.DEMStream {
	case DEMStreamApplied:
		return true
	case DEMStreamUncorrected, DEMStreamRestored:
		return false
	}
	return st.Rows[valuecheck.MetricElevation].ReasonCode != valueReasonDEMUnavailable
}

// ---------------------------------------------------------------------------
// Plan
// ---------------------------------------------------------------------------

// metricPlan is the outcome for one metric.
type metricPlan struct {
	// Decision is the decision to store; nil = none.
	Decision *valueDecision
	// Effective is the source whose value applies (file on fallback).
	Effective valuecheck.Source
	// Fallback: Decision's source has no candidate; the file value applies.
	Fallback bool
	// Value and Loss are the effective values (Loss for elevation).
	Value, Loss *float64
	// KeepColumns: the effective value is unknown; the stored columns stay.
	KeepColumns bool
	// Checked: the plan rests on a check result.
	Checked      bool
	Verdict      valuecheck.Verdict
	ReasonCode   string
	ReasonParams map[string]float64
	Hint         valuecheck.HintVisibility
	Review       string
}

// totalsPlan is the outcome of planActivityTotals.
type totalsPlan struct {
	Metrics map[valuecheck.Metric]*metricPlan
	// Columns are the governed columns to store.
	Columns totalsColumns
	// NeedsStream: the maximum speed of a non-file distance needs a speed
	// summary the check result lacks (cached before it existed); derive
	// it from the stored stream and plan again.
	NeedsStream bool
}

// planActivityTotals applies the user decision, selects the effective
// source per metric (valuecheck.Select), falls back to the file value
// when a decided source has no candidate, and derives the effective
// columns. res is nil when the check was skipped: decisions are then kept
// and their stored applied values reused. It writes nothing.
func planActivityTotals(st totalsState, res *valuecheck.Result, policy map[valuecheck.Metric]valuecheck.DevicePolicy, settings totalsSettings) (totalsPlan, error) {
	decisions := make(map[valuecheck.Metric]*valueDecision, len(st.Decisions))
	maps.Copy(decisions, st.Decisions)
	if ud := st.UserDecision; ud != nil {
		if err := applyUserDecision(st, res, ud, decisions); err != nil {
			return totalsPlan{}, err
		}
	}

	plan := totalsPlan{Metrics: map[valuecheck.Metric]*metricPlan{}}
	for _, m := range valueMetrics {
		var mr *valuecheck.MetricResult
		if res != nil {
			mr = resultMetric(res, m)
		}
		plan.Metrics[m] = planMetric(st, m, decisions[m], mr, policy[m], settings)
	}
	plan.Columns, plan.NeedsStream = planColumns(st, res, plan.Metrics)
	return plan, nil
}

func resultMetric(res *valuecheck.Result, m valuecheck.Metric) *valuecheck.MetricResult {
	switch m {
	case valuecheck.MetricDistance:
		return &res.Distance
	case valuecheck.MetricElevation:
		return &res.Elevation
	default:
		return &res.MovingTime
	}
}

// validValueSources lists the sources a decision may name per metric.
var validValueSources = map[valuecheck.Metric][]valuecheck.Source{
	valuecheck.MetricDistance:   {valuecheck.SourceFile, valuecheck.SourceGPS, valuecheck.SourceGroup},
	valuecheck.MetricElevation:  {valuecheck.SourceFile, valuecheck.SourceRecording, valuecheck.SourceDEM, valuecheck.SourceGroup},
	valuecheck.MetricMovingTime: {valuecheck.SourceFile, valuecheck.SourceRecording},
}

// valueMetricSources returns the sources a decision of m may name;
// ErrInvalidValueDecision for a metric without decisions.
func valueMetricSources(m valuecheck.Metric) ([]valuecheck.Source, error) {
	sources, ok := validValueSources[m]
	if !ok {
		return nil, fmt.Errorf("%w: metric %q", ErrInvalidValueDecision, m)
	}
	return sources, nil
}

// checkValueDecisionVersion returns ErrValueDecisionVersion when ifVersion
// is set and differs from the stored version (0 without a row).
func checkValueDecisionVersion(ifVersion *int, stored int) error {
	if ifVersion != nil && *ifVersion != stored {
		return fmt.Errorf("%w: have %d, stored %d", ErrValueDecisionVersion, *ifVersion, stored)
	}
	return nil
}

func applyUserDecision(st totalsState, res *valuecheck.Result, ud *UserDecision, decisions map[valuecheck.Metric]*valueDecision) error {
	sources, err := valueMetricSources(ud.Metric)
	if err != nil {
		return err
	}
	stored := 0
	if r := st.Rows[ud.Metric]; r.Exists {
		stored = r.Version
	}
	if err := checkValueDecisionVersion(ud.IfVersion, stored); err != nil {
		return err
	}
	if ud.Revert {
		if ud.Clear || ud.Source != "" || ud.SourceActivityID != "" {
			return fmt.Errorf("%w: revert names no source", ErrInvalidValueDecision)
		}
		if res == nil {
			return fmt.Errorf("%w: revert needs the check (SkipCheck)", ErrInvalidValueDecision)
		}
		d := decisions[ud.Metric]
		if d == nil || d.Origin != valuecheck.OriginAuto || isValueFallbackReason(st.Rows[ud.Metric].ReasonCode) ||
			!st.File.metric(ud.Metric).known() {
			return fmt.Errorf("%w: %s", ErrValueNothingToRevert, ud.Metric)
		}
		delete(decisions, ud.Metric)
		return nil
	}
	if ud.Clear {
		delete(decisions, ud.Metric)
		return nil
	}
	if !slices.Contains(sources, ud.Source) {
		return fmt.Errorf("%w: source %q for %s", ErrInvalidValueDecision, ud.Source, ud.Metric)
	}
	if (ud.Source == valuecheck.SourceGroup) != (ud.SourceActivityID != "") {
		return fmt.Errorf("%w: a source activity goes with source group only", ErrInvalidValueDecision)
	}
	d := &valueDecision{Source: ud.Source, Origin: valuecheck.OriginUser, SourceActivityID: ud.SourceActivityID}
	if ud.Metric == valuecheck.MetricElevation && ud.Source == valuecheck.SourceDEM {
		// dem is the one source that changes stored rows: the decision is
		// valid only together with the elevation model rewrite.
		switch st.DEMStream {
		case DEMStreamApplied:
		case DEMStreamUncorrected:
			// The stored altitude is the recorded one: the decision is
			// stored with the dem_unavailable fallback (planMetric) until
			// a rewrite applies the elevation model.
			decisions[ud.Metric] = d
			return nil
		default:
			return fmt.Errorf("%w: dem needs the elevation model rewrite in the same transaction", ErrInvalidValueDecision)
		}
	}
	if res == nil && ud.Source != valuecheck.SourceFile {
		return fmt.Errorf("%w: source %q needs the check (SkipCheck)", ErrInvalidValueDecision, ud.Source)
	}
	if res != nil && !candidateAvailable(resultMetric(res, ud.Metric), d) {
		return fmt.Errorf("%w: %s %s", ErrValueSourceUnavailable, ud.Metric, ud.Source)
	}
	decisions[ud.Metric] = d
	return nil
}

// decisionCandidate returns the check's candidate for a decision's source.
func decisionCandidate(mr *valuecheck.MetricResult, d *valueDecision) *valuecheck.Candidate {
	for i := range mr.Candidates {
		c := &mr.Candidates[i]
		if c.Source == d.Source && (d.Source != valuecheck.SourceGroup || c.SourceActivityID == d.SourceActivityID) {
			return c
		}
	}
	return nil
}

// candidateAvailable reports whether the decided source has a candidate:
// file always, every other source when the check offers it (gps without
// fixes, a sibling that is gone or no longer a group candidate, recording
// while the altitude is DEM, and every source of an unchecked metric have
// none).
func candidateAvailable(mr *valuecheck.MetricResult, d *valueDecision) bool {
	return d.Source == valuecheck.SourceFile || decisionCandidate(mr, d) != nil
}

// keepsAutoDecision reports whether the existing decision is an automatic
// one that stays with the global switch off: an auto decision, or a
// device_rule decision whose device has no rule for the metric any more,
// which counts as auto.
func keepsAutoDecision(existing *valueDecision, policy valuecheck.DevicePolicy) bool {
	if existing == nil {
		return false
	}
	return existing.Origin == valuecheck.OriginAuto ||
		(existing.Origin == valuecheck.OriginDeviceRule && policy == valuecheck.PolicyNone)
}

func planMetric(st totalsState, m valuecheck.Metric, existing *valueDecision, mr *valuecheck.MetricResult, policy valuecheck.DevicePolicy, settings totalsSettings) *metricPlan {
	row := st.Rows[m]
	file := *st.File.metric(m)
	p := &metricPlan{Decision: existing, Hint: valuecheck.HintNone}
	userDecides := st.UserDecision != nil && st.UserDecision.Metric == m
	// reverted: the user took back the automatic decision now or before
	// (valueParamAutoReverted) and nothing has changed it since.
	reverted := userDecides && st.UserDecision.Revert ||
		!userDecides && existing == nil && !file.Changed && row.ReasonParams[valueParamAutoReverted] == 1

	if mr != nil {
		var ex *valuecheck.Decision
		if existing != nil {
			ex = &valuecheck.Decision{Origin: existing.Origin, Source: existing.Source}
		}
		sel := valuecheck.Select(valuecheck.SelectionInput{
			Existing:       ex,
			Policy:         policy,
			Verdict:        mr.Verdict,
			Candidate:      mr.Replacement,
			CandidateGood:  mr.Replacement != "",
			Uncorroborated: mr.Uncorroborated,
			// With the switch off no new auto decision is made, but an
			// existing one stays. A device_rule decision whose rule is
			// gone counts as auto. A reverted metric gets no new one.
			GlobalSwitch: settings.AutoCorrection && !reverted || keepsAutoDecision(existing, policy),
			HintOnly:     mr.Eligibility.Status == valuecheck.EligibilityHintOnly,
		})
		switch sel.Action {
		case valuecheck.ActionKeep:
			p.Decision = existing
		case valuecheck.ActionSet:
			p.Decision = &valueDecision{Source: sel.Set.Source, Origin: sel.Set.Origin}
			if sel.Set.Origin == valuecheck.OriginDeviceRule {
				p.Decision.RuleDeviceID = st.RecordingDeviceID
			}
		default:
			p.Decision = nil
		}
		p.Checked = true
		p.Hint = sel.Hint
		p.Verdict = mr.Verdict
		p.ReasonCode = string(mr.ReasonCode)
		p.ReasonParams = cloneParams(mr.ReasonParams)
	} else if !file.Changed {
		// Not checked: the stored verdict still describes the stored file
		// values.
		p.Verdict, p.ReasonCode, p.ReasonParams = row.Verdict, row.ReasonCode, cloneParams(row.ReasonParams)
		if isValueFallbackReason(row.ReasonCode) {
			p.ReasonCode = ""
		}
	}

	p.Effective = valuecheck.SourceFile
	if p.Decision != nil {
		p.Effective = p.Decision.Source
	}
	switch {
	case p.Effective == valuecheck.SourceFile:
	case mr != nil:
		if c := decisionCandidate(mr, p.Decision); c != nil {
			p.Value, p.Loss = new(c.Value), c.LossValue
		} else {
			p.Fallback, p.Effective = true, valuecheck.SourceFile
		}
	default:
		// Not checked: the decision keeps its stored applied value; a
		// decision without one (or a new one) keeps the columns.
		if row.Decision.equal(p.Decision) && row.AppliedValue != nil {
			p.Value, p.Loss = row.AppliedValue, row.AppliedLossValue
		} else {
			p.KeepColumns = true
		}
		if isValueFallbackReason(row.ReasonCode) && row.Decision.equal(p.Decision) {
			// The stored fallback stands until the next check.
			p.Fallback, p.Effective, p.Value, p.Loss, p.KeepColumns = true, valuecheck.SourceFile, nil, nil, false
			p.ReasonCode = row.ReasonCode
		}
	}
	if p.Effective == valuecheck.SourceFile {
		if file.known() {
			p.Value, p.Loss = file.Value, file.Loss
		} else {
			p.KeepColumns = true
		}
	}
	if p.Fallback && !isValueFallbackReason(p.ReasonCode) {
		p.ReasonCode = valueReasonSourceUnavailable
		if m == valuecheck.MetricElevation && p.Decision.Source == valuecheck.SourceDEM && !st.altitudeIsDEM() {
			p.ReasonCode = valueReasonDEMUnavailable
		}
	}
	if row.migrated() && row.Decision.equal(p.Decision) && !userDecides {
		// The carried-over decision stands: keep its marker. A new user
		// decision for the metric is the user's own and drops it.
		if p.ReasonParams == nil {
			p.ReasonParams = map[string]float64{}
		}
		p.ReasonParams[valueParamMigrated] = 1
	}
	if m == valuecheck.MetricMovingTime && st.File.MovingTimeIsElapsedFallback {
		if p.ReasonParams == nil {
			p.ReasonParams = map[string]float64{}
		}
		p.ReasonParams[valueParamFileElapsedFallback] = 1
	}
	delete(p.ReasonParams, valueParamAutoReverted)
	if reverted && p.Decision == nil {
		if p.ReasonParams == nil {
			p.ReasonParams = map[string]float64{}
		}
		p.ReasonParams[valueParamAutoReverted] = 1
	}
	p.Review = reviewState(row, p)
	return p
}

// reviewState derives the review state: a fallback, a new or changed automatic
// decision and a shown hint are open; a user decision is acknowledged; an
// unchanged automatic decision, an unchanged fallback and an identical
// verdict the user already acknowledged keep their state; a hidden or no
// hint has none.
func reviewState(row valueRow, p *metricPlan) string {
	sameDecision := row.Exists && row.Decision.equal(p.Decision)
	switch {
	case p.Fallback:
		if sameDecision && row.ReasonCode == p.ReasonCode && row.ReviewState == valueReviewAcknowledged {
			return valueReviewAcknowledged
		}
		return valueReviewOpen
	case p.Decision != nil && p.Decision.Origin == valuecheck.OriginUser:
		return valueReviewAcknowledged
	case p.Decision != nil:
		if sameDecision && !isValueFallbackReason(row.ReasonCode) && row.ReviewState != "" {
			return row.ReviewState
		}
		return valueReviewOpen
	case !p.Checked:
		// Not checked: the stored state stands while the stored verdict
		// does.
		if sameDecision && row.Verdict == p.Verdict && p.Verdict != "" {
			return row.ReviewState
		}
		return ""
	case p.Hint == valuecheck.HintShown:
		if row.Exists && row.Decision == nil && row.Verdict == p.Verdict && row.ReviewState == valueReviewAcknowledged {
			return valueReviewAcknowledged
		}
		return valueReviewOpen
	}
	return ""
}

// planColumns derives the governed columns from the per-metric plans; res
// is the check result (nil when the check was skipped).
func planColumns(st totalsState, res *valuecheck.Result, mp map[valuecheck.Metric]*metricPlan) (totalsColumns, bool) {
	cur := st.Columns
	col := cur
	dist := mp[valuecheck.MetricDistance]
	elev := mp[valuecheck.MetricElevation]
	mt := mp[valuecheck.MetricMovingTime]

	if !dist.KeepColumns {
		col.DistanceM = dist.Value
	}
	if !elev.KeepColumns {
		col.ElevationGainM, col.ElevationLossM = elev.Value, elev.Loss
	}
	if !mt.KeepColumns {
		col.MovingTimeS = roundPtr(mt.Value)
	}

	needsStream := false
	distFile := dist.Effective == valuecheck.SourceFile
	if distFile && mt.Effective == valuecheck.SourceFile {
		// Both file values apply, so do the file speeds.
		if !dist.KeepColumns {
			col.AvgSpeedMS, col.MaxSpeedMS = st.File.AvgSpeedMS, st.File.MaxSpeedMS
		}
	} else {
		col.AvgSpeedMS = nil
		if col.DistanceM != nil && col.MovingTimeS != nil && *col.MovingTimeS > 0 {
			col.AvgSpeedMS = new(*col.DistanceM / *col.MovingTimeS)
		}
		switch {
		case distFile:
			if !dist.KeepColumns {
				col.MaxSpeedMS = st.File.MaxSpeedMS
			}
		case dist.Value == nil:
			// Not checked and no applied value known: keep the column.
		case res == nil:
			// Without a check (SkipCheck) the stored maximum stays.
		case res.Speeds == nil:
			// A cached result without the speed summary.
			needsStream = dist.Checked
		default:
			col.MaxSpeedMS = res.Speeds.MaxSpeedMS(dist.Effective, *dist.Value)
		}
	}

	col.DistanceSource = "device"
	if !distFile {
		col.DistanceSource = "computed"
	}
	switch elev.Effective {
	case valuecheck.SourceDEM:
		col.ElevationSource = "dem"
	case valuecheck.SourceRecording, valuecheck.SourceGroup:
		// Like a gps or group distance (computed), a group elevation is
		// derived from a recording, not reported by this file.
		col.ElevationSource = "recording"
	default:
		col.ElevationSource = "device"
	}
	return col, needsStream
}

// newRow builds the decision row to store for metric m.
func (st *totalsState) newRow(m valuecheck.Metric, p *metricPlan, checked bool, now time.Time) valueRow {
	old := st.Rows[m]
	f := *st.File.metric(m)
	r := valueRow{
		Exists:        true,
		Decision:      p.Decision,
		Verdict:       p.Verdict,
		ReasonCode:    p.ReasonCode,
		ReasonParams:  p.ReasonParams,
		FileValue:     f.Value,
		FileLossValue: f.Loss,
		FileOrigin:    f.Origin,
		ReviewState:   p.Review,
		Version:       old.Version,
	}
	if m == valuecheck.MetricDistance {
		r.FileAvgSpeedMS, r.FileMaxSpeedMS = st.File.AvgSpeedMS, st.File.MaxSpeedMS
	}
	r.AppliedValue, r.AppliedLossValue = p.Value, p.Loss
	if p.KeepColumns {
		switch m {
		case valuecheck.MetricDistance:
			r.AppliedValue = st.Columns.DistanceM
		case valuecheck.MetricElevation:
			r.AppliedValue, r.AppliedLossValue = st.Columns.ElevationGainM, st.Columns.ElevationLossM
		default:
			r.AppliedValue = st.Columns.MovingTimeS
		}
	}
	if m == valuecheck.MetricMovingTime {
		r.AppliedValue = roundPtr(r.AppliedValue)
	}
	if checked {
		r.AlgorithmVersion = new(valuecheck.AlgorithmVersion)
	} else {
		r.AlgorithmVersion = old.AlgorithmVersion
	}
	if r.ReviewState == valueReviewAcknowledged {
		r.AcknowledgedAt = old.AcknowledgedAt
		if old.ReviewState != valueReviewAcknowledged || r.AcknowledgedAt == nil {
			r.AcknowledgedAt = &now
		}
	}
	return r
}

// sameContent reports whether two rows store the same content (version
// and timestamps aside).
func (r valueRow) sameContent(o valueRow) bool {
	return r.Exists == o.Exists &&
		r.Decision.equal(o.Decision) &&
		r.Verdict == o.Verdict &&
		r.ReasonCode == o.ReasonCode &&
		paramsEqual(r.ReasonParams, o.ReasonParams) &&
		floatPtrEqual(r.FileValue, o.FileValue) &&
		floatPtrEqual(r.FileLossValue, o.FileLossValue) &&
		floatPtrEqual(r.FileAvgSpeedMS, o.FileAvgSpeedMS) &&
		floatPtrEqual(r.FileMaxSpeedMS, o.FileMaxSpeedMS) &&
		r.FileOrigin == o.FileOrigin &&
		floatPtrEqual(r.AppliedValue, o.AppliedValue) &&
		floatPtrEqual(r.AppliedLossValue, o.AppliedLossValue) &&
		intPtrEqual(r.AlgorithmVersion, o.AlgorithmVersion) &&
		r.ReviewState == o.ReviewState &&
		timePtrEqual(r.AcknowledgedAt, o.AcknowledgedAt)
}

func changedMetrics(old, col totalsColumns) []valuecheck.Metric {
	var out []valuecheck.Metric
	if !floatPtrEqual(old.DistanceM, col.DistanceM) || !floatPtrEqual(old.AvgSpeedMS, col.AvgSpeedMS) || !floatPtrEqual(old.MaxSpeedMS, col.MaxSpeedMS) {
		out = append(out, valuecheck.MetricDistance)
	}
	if !floatPtrEqual(old.ElevationGainM, col.ElevationGainM) || !floatPtrEqual(old.ElevationLossM, col.ElevationLossM) ||
		old.ElevationSource != col.ElevationSource {
		out = append(out, valuecheck.MetricElevation)
	}
	if !floatPtrEqual(old.MovingTimeS, col.MovingTimeS) {
		out = append(out, valuecheck.MetricMovingTime)
	}
	return out
}

func floatPtrEqual(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func paramsEqual(a, b map[string]float64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func cloneParams(p map[string]float64) map[string]float64 {
	if len(p) == 0 {
		return nil
	}
	out := make(map[string]float64, len(p))
	maps.Copy(out, p)
	return out
}

func roundPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	return new(math.Round(*v))
}

// ---------------------------------------------------------------------------
// Database access
// ---------------------------------------------------------------------------

// totalsActivity is the activity row as ApplyActivityTotalsTx reads it.
type totalsActivity struct {
	UserID, ParentID   string
	IsParent           bool
	RecordingDeviceID  string
	OriginalFileFormat string
	PlatformLinked     bool
	Columns            totalsColumns
}

// defaultOrigins are the origins of file values that carry none: the class
// of the activity's original file, or platform for an activity that came
// from a platform without a file.
func (a totalsActivity) defaultOrigins() model.TotalsOrigins {
	return model.TotalsOrigins{}.OrDefault(a.OriginalFileFormat, a.PlatformLinked && a.OriginalFileFormat == "")
}

// multisportParentSQL is true when activity a is a multisport parent: it
// has child rows. Sources a legacy fusion hid under the merged
// activity through parent_id are not children; the fusion memberships
// tell them apart.
const multisportParentSQL = `EXISTS (
		SELECT 1 FROM activities c
		WHERE c.parent_id = a.id
		  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m
		                  WHERE m.merged_id = a.id AND m.source_id = c.id))`

// multisportParentIDSQL is activity a's multisport parent, NULL for a
// fusion source hidden under its merged activity. The database function
// skadia_reject_grouped_multisport_leg uses the same rule.
const multisportParentIDSQL = `(CASE WHEN EXISTS (
		SELECT 1 FROM activity_fusion_memberships m
		WHERE m.merged_id = a.parent_id AND m.source_id = a.id)
	THEN NULL ELSE a.parent_id::text END)`

func loadTotalsActivityForUpdate(ctx context.Context, tx pgx.Tx, activityID string) (totalsActivity, error) {
	return loadTotalsActivity(ctx, tx, activityID, true)
}

// platformLinkedSQL is true when activity a was imported from a platform
// (model.TotalsOrigins.OrDefault).
const platformLinkedSQL = `(a.komoot_tour_id IS NOT NULL OR a.strava_activity_id IS NOT NULL OR a.garmin_activity_id IS NOT NULL)`

// loadTotalsActivity reads the activity row; forUpdate locks it.
func loadTotalsActivity(ctx context.Context, q Querier, activityID string, forUpdate bool) (totalsActivity, error) {
	var a totalsActivity
	var parentID, deviceID, format, distSrc, elevSrc *string
	var moving *int32
	err := q.QueryRow(ctx, `
		SELECT a.user_id::text, `+multisportParentIDSQL+`,
		       `+multisportParentSQL+`,
		       a.recording_device_id::text, a.original_file_format,
		       `+platformLinkedSQL+`,
		       a.distance_m, a.elevation_gain_m, a.elevation_loss_m, a.moving_time_s,
		       a.avg_speed_ms, a.max_speed_ms, a.distance_source, a.elevation_source
		FROM activities a
		WHERE a.id = $1`+lockClause(forUpdate, " FOR UPDATE OF a"), activityID).Scan(
		&a.UserID, &parentID, &a.IsParent, &deviceID, &format, &a.PlatformLinked,
		&a.Columns.DistanceM, &a.Columns.ElevationGainM, &a.Columns.ElevationLossM, &moving,
		&a.Columns.AvgSpeedMS, &a.Columns.MaxSpeedMS, &distSrc, &elevSrc)
	if err != nil {
		return a, fmt.Errorf("load activity totals %s: %w", activityID, err)
	}
	a.ParentID = strOrEmpty(parentID)
	a.RecordingDeviceID = strOrEmpty(deviceID)
	a.OriginalFileFormat = strings.ToLower(strOrEmpty(format))
	if moving != nil {
		a.Columns.MovingTimeS = new(float64(*moving))
	}
	a.Columns.DistanceSource = strOrEmpty(distSrc)
	a.Columns.ElevationSource = strOrEmpty(elevSrc)
	return a, nil
}

func strOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func loadValueRowsForUpdate(ctx context.Context, tx pgx.Tx, activityID string) (map[valuecheck.Metric]valueRow, error) {
	return loadValueRows(ctx, tx, activityID, true)
}

// lockClause returns clause when lock is set.
func lockClause(lock bool, clause string) string {
	if lock {
		return clause
	}
	return ""
}

// loadValueRows reads the decision rows of an activity; forUpdate locks
// them.
func loadValueRows(ctx context.Context, q Querier, activityID string, forUpdate bool) (map[valuecheck.Metric]valueRow, error) {
	rows, err := q.Query(ctx, `
		SELECT metric, source, origin, source_activity_id::text, rule_device_id::text,
		       verdict, reason_code, reason_params,
		       file_value, file_loss_value, file_avg_speed_ms, file_max_speed_ms, file_origin,
		       applied_value, applied_loss_value, algorithm_version,
		       review_state, acknowledged_at, version
		FROM activity_value_decisions
		WHERE activity_id = $1
		ORDER BY metric`+lockClause(forUpdate, " FOR UPDATE"), activityID)
	if err != nil {
		return nil, fmt.Errorf("load value decisions: %w", err)
	}
	defer rows.Close()
	out := map[valuecheck.Metric]valueRow{}
	for rows.Next() {
		var r valueRow
		var metric string
		var source, origin, srcAct, ruleDev, verdict, reason, fileOrigin, review *string
		var params []byte
		if err := rows.Scan(&metric, &source, &origin, &srcAct, &ruleDev,
			&verdict, &reason, &params,
			&r.FileValue, &r.FileLossValue, &r.FileAvgSpeedMS, &r.FileMaxSpeedMS, &fileOrigin,
			&r.AppliedValue, &r.AppliedLossValue, &r.AlgorithmVersion,
			&review, &r.AcknowledgedAt, &r.Version); err != nil {
			return nil, fmt.Errorf("scan value decision: %w", err)
		}
		r.Exists = true
		if source != nil && origin != nil {
			r.Decision = &valueDecision{
				Source:           valuecheck.Source(*source),
				Origin:           valuecheck.DecisionOrigin(*origin),
				SourceActivityID: strOrEmpty(srcAct),
				RuleDeviceID:     strOrEmpty(ruleDev),
			}
		}
		r.Verdict = valuecheck.Verdict(strOrEmpty(verdict))
		r.ReasonCode = strOrEmpty(reason)
		if len(params) > 0 {
			if err := json.Unmarshal(params, &r.ReasonParams); err != nil {
				return nil, fmt.Errorf("decode reason params: %w", err)
			}
		}
		r.FileOrigin = model.TotalsOrigin(strOrEmpty(fileOrigin))
		r.ReviewState = strOrEmpty(review)
		out[valuecheck.Metric(metric)] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("value decision rows: %w", err)
	}
	return out, nil
}

func loadTotalsSettings(ctx context.Context, q Querier, userID string) (totalsSettings, error) {
	s := totalsSettings{AutoCorrection: true}
	err := q.QueryRow(ctx, `
		SELECT enable_value_auto_correction FROM user_enrichment_settings WHERE user_id = $1`,
		userID).Scan(&s.AutoCorrection)
	if errors.Is(err, pgx.ErrNoRows) {
		return totalsSettings{AutoCorrection: true}, nil
	}
	if err != nil {
		return s, fmt.Errorf("load value settings: %w", err)
	}
	return s, nil
}

func loadDevicePolicies(ctx context.Context, q Querier, deviceID string) (map[valuecheck.Metric]valuecheck.DevicePolicy, error) {
	out := map[valuecheck.Metric]valuecheck.DevicePolicy{}
	if deviceID == "" {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT metric, policy FROM device_value_rules WHERE device_id = $1`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("load device value rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m, p string
		if err := rows.Scan(&m, &p); err != nil {
			return nil, fmt.Errorf("scan device value rule: %w", err)
		}
		out[valuecheck.Metric(m)] = valuecheck.DevicePolicy(p)
	}
	return out, rows.Err()
}

// valueCheckResult returns the check result for the given file values,
// from the cache when its input hash matches, else computed and cached
// (prepareWrite), cached best effort (prepareRead, prepareDryRun) or not
// cached (preparePreview).
func valueCheckResult(ctx context.Context, tx pgx.Tx, activityID, userID string, file valuecheck.FileValues, altitudeIsDEM bool, mode prepareMode) (valuecheck.Result, error) {
	var cache ValueCheckCache = PgValueCheckCache{}
	key, err := ValueCheckKeyTx(ctx, tx, activityID, file, altitudeIsDEM)
	if err != nil {
		return valuecheck.Result{}, err
	}
	hash, cached, ok, err := cache.Get(ctx, tx, activityID)
	if err != nil {
		return valuecheck.Result{}, err
	}
	if ok && hash == key.Hash() {
		return cached, nil
	}
	ci, k, err := LoadValueCheckInputTx(ctx, tx, activityID, file, altitudeIsDEM)
	if err != nil {
		return valuecheck.Result{}, err
	}
	res := valuecheck.Check(ci)
	switch mode {
	case prepareWrite:
		if err := cache.Put(ctx, tx, activityID, userID, k.Hash(), res); err != nil {
			return valuecheck.Result{}, err
		}
	case prepareRead, prepareDryRun:
		storeValueCheckBestEffort(ctx, tx, cache, activityID, userID, k.Hash(), res)
	}
	return res, nil
}

// writeTotalsColumns updates the governed columns that differ.
func writeTotalsColumns(ctx context.Context, tx pgx.Tx, activityID string, old, col totalsColumns) error {
	var sets []string
	args := []any{activityID}
	add := func(name string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", name, len(args)))
	}
	if !floatPtrEqual(old.DistanceM, col.DistanceM) {
		add("distance_m", col.DistanceM)
	}
	if !floatPtrEqual(old.ElevationGainM, col.ElevationGainM) {
		add("elevation_gain_m", col.ElevationGainM)
	}
	if !floatPtrEqual(old.ElevationLossM, col.ElevationLossM) {
		add("elevation_loss_m", col.ElevationLossM)
	}
	if !floatPtrEqual(old.MovingTimeS, col.MovingTimeS) {
		var v *int64
		if col.MovingTimeS != nil {
			v = new(int64(*col.MovingTimeS))
		}
		add("moving_time_s", v)
	}
	if !floatPtrEqual(old.AvgSpeedMS, col.AvgSpeedMS) {
		add("avg_speed_ms", col.AvgSpeedMS)
	}
	if !floatPtrEqual(old.MaxSpeedMS, col.MaxSpeedMS) {
		add("max_speed_ms", col.MaxSpeedMS)
	}
	if old.DistanceSource != col.DistanceSource {
		add("distance_source", col.DistanceSource)
	}
	if old.ElevationSource != col.ElevationSource {
		add("elevation_source", col.ElevationSource)
	}
	if len(sets) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET `+strings.Join(sets, ", ")+` WHERE id = $1`, args...); err != nil {
		return fmt.Errorf("write activity totals: %w", err)
	}
	return nil
}

// writeValueRow inserts the row or, when its content changed, updates it
// with version + 1.
func writeValueRow(ctx context.Context, tx pgx.Tx, activityID, userID string, m valuecheck.Metric, old, r valueRow) error {
	if old.Exists && old.sameContent(r) {
		return nil
	}
	var source, origin, srcAct, ruleDev *string
	if d := r.Decision; d != nil {
		source, origin = new(string(d.Source)), new(string(d.Origin))
		srcAct, ruleDev = nullString(d.SourceActivityID), nullString(d.RuleDeviceID)
	}
	var params []byte
	if len(r.ReasonParams) > 0 {
		b, err := json.Marshal(r.ReasonParams)
		if err != nil {
			return fmt.Errorf("encode reason params: %w", err)
		}
		params = b
	}
	args := []any{
		activityID, userID, string(m), source, origin, srcAct, ruleDev,
		nullString(string(r.Verdict)), nullString(r.ReasonCode), params,
		r.FileValue, r.FileLossValue, r.FileAvgSpeedMS, r.FileMaxSpeedMS, nullString(string(r.FileOrigin)),
		r.AppliedValue, r.AppliedLossValue, r.AlgorithmVersion,
		nullString(r.ReviewState), r.AcknowledgedAt,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions (
			activity_id, user_id, metric, source, origin, source_activity_id, rule_device_id,
			verdict, reason_code, reason_params,
			file_value, file_loss_value, file_avg_speed_ms, file_max_speed_ms, file_origin,
			applied_value, applied_loss_value, algorithm_version,
			review_state, acknowledged_at)
		VALUES ($1, $2, $3, $4, $5, $6::uuid, $7::uuid, $8, $9, $10::jsonb,
		        $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
		ON CONFLICT (activity_id, metric) DO UPDATE SET
			source = EXCLUDED.source,
			origin = EXCLUDED.origin,
			source_activity_id = EXCLUDED.source_activity_id,
			rule_device_id = EXCLUDED.rule_device_id,
			verdict = EXCLUDED.verdict,
			reason_code = EXCLUDED.reason_code,
			reason_params = EXCLUDED.reason_params,
			file_value = EXCLUDED.file_value,
			file_loss_value = EXCLUDED.file_loss_value,
			file_avg_speed_ms = EXCLUDED.file_avg_speed_ms,
			file_max_speed_ms = EXCLUDED.file_max_speed_ms,
			file_origin = EXCLUDED.file_origin,
			applied_value = EXCLUDED.applied_value,
			applied_loss_value = EXCLUDED.applied_loss_value,
			algorithm_version = EXCLUDED.algorithm_version,
			review_state = EXCLUDED.review_state,
			acknowledged_at = EXCLUDED.acknowledged_at,
			version = activity_value_decisions.version + 1`, args...); err != nil {
		return fmt.Errorf("write value decision %s: %w", m, err)
	}
	return nil
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
