package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Errors of the value decision API besides those of ApplyActivityTotals.
var (
	// ErrValueNothingToAcknowledge: the metric has no open or acknowledged
	// item (no decision, fallback or shown hint).
	ErrValueNothingToAcknowledge = errors.New("value decision has nothing to acknowledge")
	// ErrValueCheckNotApplicable: the activity is a multisport parent; its
	// totals are the aggregate of its children.
	ErrValueCheckNotApplicable = errors.New("value check not applicable to a multisport parent")
)

// ActivityValueCheck is the value_check object of the activity detail and
// the state returned by the value decision API. The decision fields come
// from the stored decision rows; candidates and eligibility come from the
// current check result. Stale reports that a re-evaluation would change
// the stored rows or totals (the read path never writes them).
type ActivityValueCheck struct {
	Stale bool `json:"stale"`
	// DerivedFields lists the per-point stream fields the streams API
	// replaces or drops for this activity (EffectiveDerivedFieldsTx); empty
	// when it serves the stored values, also when a decided source cannot
	// be derived from the stored rows.
	DerivedFields []string `json:"derived_fields"`
	// RecomputePending: the activity waits for (or is in) the derived
	// recompute after a totals change, or a queued re-check of its totals
	// after a check input changed (a row in
	// activity_derived_recompute_queue); per-point derived values such as
	// laps, splits and best efforts, and after a pending re-check the
	// totals, may still show the previous state.
	RecomputePending bool                `json:"recompute_pending"`
	AlgorithmVersion int                 `json:"algorithm_version"`
	Distance         ActivityValueMetric `json:"distance"`
	Elevation        ActivityValueMetric `json:"elevation"`
	MovingTime       ActivityValueMetric `json:"moving_time"`
	// DEMFacts are the stored facts of the elevation model's availability,
	// read in the same snapshot; the handler completes
	// Elevation.DEMAvailability from them with the capability and the
	// coverage.
	DEMFacts DEMAvailabilityFacts `json:"-"`
}

// Metric returns the state of metric m.
func (c *ActivityValueCheck) Metric(m valuecheck.Metric) *ActivityValueMetric {
	switch m {
	case valuecheck.MetricDistance:
		return &c.Distance
	case valuecheck.MetricElevation:
		return &c.Elevation
	default:
		return &c.MovingTime
	}
}

// ActivityValueMetric is the state of one governed metric.
type ActivityValueMetric struct {
	// EffectiveSource is the source whose value applies: the decision's
	// source, or file without a decision and on an availability fallback.
	EffectiveSource valuecheck.Source `json:"effective_source"`
	// EffectiveValue (and EffectiveLossValue for elevation) is the applied
	// value.
	EffectiveValue     *float64 `json:"effective_value"`
	EffectiveLossValue *float64 `json:"effective_loss_value,omitempty"`
	// FileValue is the imported value; FileOrigin null means the imported
	// value is not known (a correction carried over from before value
	// decisions).
	FileValue     *float64 `json:"file_value"`
	FileLossValue *float64 `json:"file_loss_value,omitempty"`
	FileOrigin    *string  `json:"file_origin"`
	// Eligibility and Candidates are those of the current check result.
	Eligibility *valuecheck.MetricEligibility `json:"eligibility,omitempty"`
	Candidates  []valuecheck.Candidate        `json:"candidates"`
	// Suggested is the candidate the stored hint offers to apply
	// (valuecheck.SuggestedSource of the current check result); null when
	// nothing can be suggested, without a stored reason, or when the
	// current result's reason differs from the stored one (the notice
	// shows the stored reason).
	Suggested *ActivityValueSuggestion `json:"suggested"`
	// Verdict, ReasonCode and ReasonParams are the stored ones.
	Verdict      *string                `json:"verdict"`
	ReasonCode   *string                `json:"reason_code"`
	ReasonParams map[string]float64     `json:"reason_params,omitempty"`
	Decision     *ActivityValueDecision `json:"decision"`
	// Fallback: the decided source has no candidate; the file value
	// applies (reason_code source_unavailable or dem_unavailable).
	Fallback       bool       `json:"fallback"`
	ReviewState    *string    `json:"review_state"`
	AcknowledgedAt *time.Time `json:"acknowledged_at"`
	// Version is the decision row's version for If-Match (0 without a row).
	Version int `json:"version"`
	// Transition is the metric's pending or failed value transition (null
	// without one).
	Transition *ActivityValueTransition `json:"transition"`
	// SplitPending (true on elevation only) marks the metric's
	// state as the interim state of a split in one step that is pending or
	// running (Transition.Split set, state pending): e.g. the dem_unavailable
	// fallback between restoring the recorded altitude and applying the
	// elevation model to part 1 again belongs to the split and resolves
	// with it. Elevation requests are refused (split_in_progress) meanwhile.
	SplitPending bool `json:"split_pending"`
	// DEMAvailability (elevation only) says whether the elevation model can
	// be selected; set by the API handler.
	DEMAvailability *DEMAvailability `json:"dem_availability,omitempty"`
	// Preliminary is the assessment a re-check would store for a metric
	// that was never checked (no decision row, e.g. an activity imported
	// before the check existed): the planned verdict, reason and
	// suggestion of the current check result under the user's
	// auto-correction setting and the recording device's value rules
	// (the same plan the write path stores). It is set only when that
	// plan would open a review item (a shown hint or a new automatic or
	// device-rule decision) with verdict impossible,
	// impossible_unverified or notable; null otherwise, with a stored
	// row, and without a check result. Verdict, ReasonCode and
	// ReasonParams stay those of the stored row; nothing is written.
	Preliminary *ActivityValuePreliminary `json:"preliminary"`
}

// ActivityValuePreliminary is the unsaved assessment of a metric without a
// decision row (ActivityValueMetric.Preliminary).
type ActivityValuePreliminary struct {
	Verdict      valuecheck.Verdict `json:"verdict"`
	ReasonCode   string             `json:"reason_code"`
	ReasonParams map[string]float64 `json:"reason_params,omitempty"`
	// Suggested is the candidate the hint would offer to apply
	// (valuecheck.SuggestedSource); null when nothing can be suggested.
	Suggested *ActivityValueSuggestion `json:"suggested"`
}

// ActivityValueSuggestion is the source a hint offers to apply, with the
// recording-group sibling for source group.
type ActivityValueSuggestion struct {
	Source           valuecheck.Source `json:"source"`
	SourceActivityID string            `json:"source_activity_id,omitempty"`
}

// ActivityValueDecision is a stored decision.
type ActivityValueDecision struct {
	Source           valuecheck.Source         `json:"source"`
	Origin           valuecheck.DecisionOrigin `json:"origin"`
	SourceActivityID string                    `json:"source_activity_id,omitempty"`
	RuleDeviceID     string                    `json:"rule_device_id,omitempty"`
}

// GetActivityValueCheck returns the value check state of an activity, nil
// for a multisport parent. It takes no lock and writes
// neither totals nor decisions; a check result computed because the
// cached one no longer matches its input is stored in the cache best
// effort.
func (db *DB) GetActivityValueCheck(ctx context.Context, activityID string) (*ActivityValueCheck, error) {
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, fmt.Errorf("begin value check read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p, err := prepareActivityTotalsTx(ctx, tx, activityID, TotalsOptions{}, prepareRead)
	if err != nil {
		return nil, err
	}
	if p.Act.IsParent {
		return nil, nil
	}
	out := buildActivityValueCheck(p, time.Now().UTC())
	srcs, err := LoadEffectiveStreamSources(ctx, tx, []string{activityID})
	if err != nil {
		return nil, fmt.Errorf("load stream sources for value check: %w", err)
	}
	if out.DerivedFields, err = EffectiveDerivedFieldsTx(ctx, tx, srcs[activityID]); err != nil {
		return nil, err
	}
	if out.DerivedFields == nil {
		out.DerivedFields = []string{}
	}
	transitions, err := ValueTransitionStates(ctx, tx, activityID)
	if err != nil {
		return nil, err
	}
	for m, st := range transitions {
		if out.Metric(m).Transition, err = activityValueTransitionTx(ctx, tx, activityID, st); err != nil {
			return nil, err
		}
		out.Metric(m).SplitPending = st.Split != nil && st.State == ValueTransitionPending
	}
	if out.RecomputePending, err = derivedRecomputePendingTx(ctx, tx, activityID); err != nil {
		return nil, err
	}
	if out.DEMFacts, err = GetDEMAvailabilityFacts(ctx, tx, activityID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit value check read: %w", err)
	}
	return out, nil
}

// storeValueCheckBestEffort stores a check result computed on the read
// path. The cache holds regenerable data, so the read must neither wait on
// a writer that holds the cache row nor fail with it: the put runs in a
// savepoint with a short lock timeout and a failure is only logged. A
// result stored from an older snapshot than a concurrent writer's is
// harmless, its input hash no longer matches.
func storeValueCheckBestEffort(ctx context.Context, tx pgx.Tx, cache ValueCheckCache, activityID, userID, hash string, res valuecheck.Result) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		slog.Warn("value check cache: savepoint failed", "activity_id", activityID, "error", err)
		return
	}
	// A SET LOCAL made in a released savepoint lasts until the end of the
	// outer transaction, so the previous timeout is restored explicitly
	// before the release. A rollback reverts it on its own.
	var prevTimeout string
	err = sp.QueryRow(ctx, `SELECT current_setting('lock_timeout')`).Scan(&prevTimeout)
	if err == nil {
		err = dbaccount.SetLocal(ctx, sp, "lock_timeout", "200ms")
	}
	if err == nil {
		err = cache.Put(ctx, sp, activityID, userID, hash, res)
	}
	if err == nil {
		err = dbaccount.SetLocal(ctx, sp, "lock_timeout", prevTimeout)
	}
	if err != nil {
		slog.Debug("value check cache: read-path store skipped", "activity_id", activityID, "error", err)
		_ = sp.Rollback(ctx)
		return
	}
	if err := sp.Commit(ctx); err != nil {
		slog.Debug("value check cache: read-path store skipped", "activity_id", activityID, "error", err)
	}
}

// buildActivityValueCheck assembles the state from the stored rows, the
// stored columns and the check result, and compares the plan with the
// stored rows for Stale.
func buildActivityValueCheck(p preparedTotals, now time.Time) *ActivityValueCheck {
	st, plan := p.State, p.Plan
	out := &ActivityValueCheck{AlgorithmVersion: valuecheck.AlgorithmVersion}
	if p.Result != nil {
		out.AlgorithmVersion = p.Result.AlgorithmVersion
	}
	stale := !columnsEqual(plan.Columns, st.Columns)
	for _, m := range valueMetrics {
		row := st.Rows[m]
		mp := plan.Metrics[m]
		if !row.Exists || !row.sameContent(st.newRow(m, mp, p.Checked, now)) {
			stale = true
		}
		*out.Metric(m) = valueMetricState(st, m, row, mp, p.Result)
	}
	out.Stale = stale
	return out
}

// columnsEqual compares the governed columns by value.
func columnsEqual(a, b totalsColumns) bool {
	return floatPtrEqual(a.DistanceM, b.DistanceM) &&
		floatPtrEqual(a.ElevationGainM, b.ElevationGainM) &&
		floatPtrEqual(a.ElevationLossM, b.ElevationLossM) &&
		floatPtrEqual(a.MovingTimeS, b.MovingTimeS) &&
		floatPtrEqual(a.AvgSpeedMS, b.AvgSpeedMS) &&
		floatPtrEqual(a.MaxSpeedMS, b.MaxSpeedMS) &&
		a.DistanceSource == b.DistanceSource &&
		a.ElevationSource == b.ElevationSource
}

// valueMetricState builds the state of metric m from its stored row, its
// plan mp (what a re-check would store now) and the check result res (nil
// without a check).
func valueMetricState(st totalsState, m valuecheck.Metric, row valueRow, mp *metricPlan, res *valuecheck.Result) ActivityValueMetric {
	out := ActivityValueMetric{EffectiveSource: valuecheck.SourceFile, Candidates: []valuecheck.Candidate{}}
	if res != nil {
		mr := resultMetric(res, m)
		out.Preliminary = preliminaryAssessment(row, mp, mr)
		e := mr.Eligibility
		out.Eligibility = &e
		if mr.Candidates != nil {
			out.Candidates = mr.Candidates
		}
		// A result computed after the stored row may lead with another
		// rule; the notice shows the stored reason, so only a result with
		// that reason suggests.
		if row.Exists && row.ReasonCode != "" && row.ReasonCode == string(mr.ReasonCode) {
			if src, sib, ok := valuecheck.SuggestedSource(*mr); ok {
				out.Suggested = &ActivityValueSuggestion{Source: src, SourceActivityID: sib}
			}
		}
	}
	if !row.Exists {
		// No row: the columns hold the file values (no decision exists).
		f := st.File.metric(m)
		out.FileValue, out.FileLossValue = f.Value, f.Loss
		out.FileOrigin = nullString(string(f.Origin))
		out.EffectiveValue, out.EffectiveLossValue = f.Value, f.Loss
		return out
	}
	out.FileValue, out.FileLossValue = row.FileValue, row.FileLossValue
	out.FileOrigin = nullString(string(row.FileOrigin))
	out.EffectiveValue, out.EffectiveLossValue = row.AppliedValue, row.AppliedLossValue
	if m != valuecheck.MetricElevation {
		out.EffectiveLossValue, out.FileLossValue = nil, nil
	}
	out.Verdict = nullString(string(row.Verdict))
	out.ReasonCode = nullString(row.ReasonCode)
	out.ReasonParams = cloneParams(row.ReasonParams)
	if d := row.Decision; d != nil {
		out.Decision = &ActivityValueDecision{
			Source: d.Source, Origin: d.Origin,
			SourceActivityID: d.SourceActivityID, RuleDeviceID: d.RuleDeviceID,
		}
		out.Fallback = isValueFallbackReason(row.ReasonCode)
		if !out.Fallback {
			out.EffectiveSource = d.Source
		}
	}
	out.ReviewState = nullString(row.ReviewState)
	out.AcknowledgedAt = row.AcknowledgedAt
	out.Version = row.Version
	return out
}

// preliminaryAssessment is the assessment a re-check would store for a
// metric without a decision row (ActivityValueMetric.Preliminary), taken
// from the metric's plan: nil with a row, without a checked plan, for a
// plan that opens no review item (a hidden or no hint) and for a verdict
// other than impossible, impossible_unverified or notable.
func preliminaryAssessment(row valueRow, mp *metricPlan, mr *valuecheck.MetricResult) *ActivityValuePreliminary {
	if row.Exists || mp == nil || !mp.Checked || mp.Review != valueReviewOpen {
		return nil
	}
	switch mp.Verdict {
	case valuecheck.VerdictImpossible, valuecheck.VerdictImpossibleUnverified, valuecheck.VerdictNotable:
	default:
		return nil
	}
	out := &ActivityValuePreliminary{
		Verdict:      mp.Verdict,
		ReasonCode:   mp.ReasonCode,
		ReasonParams: cloneParams(mp.ReasonParams),
	}
	if src, sib, ok := valuecheck.SuggestedSource(*mr); ok {
		out.Suggested = &ActivityValueSuggestion{Source: src, SourceActivityID: sib}
	}
	return out
}

// requireValueCheckTargetTx returns ErrActivityNotFound for a missing
// activity and ErrValueCheckNotApplicable for a multisport parent.
func requireValueCheckTargetTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	var parent bool
	if err := tx.QueryRow(ctx, `SELECT `+multisportParentSQL+` FROM activities a WHERE a.id = $1`,
		activityID).Scan(&parent); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrActivityNotFound
		}
		return fmt.Errorf("load value decision target: %w", err)
	}
	if parent {
		return ErrValueCheckNotApplicable
	}
	return nil
}

// ValueDecisionVersion returns the version of the metric's decision row, 0
// without a row.
func (db *DB) ValueDecisionVersion(ctx context.Context, activityID string, m valuecheck.Metric) (int, error) {
	var v int
	err := db.Pool.QueryRow(ctx, `
		SELECT version FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`,
		activityID, string(m)).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read value decision version: %w", err)
	}
	return v, nil
}

// AcknowledgeActivityValueDecision marks the open item of one metric (a
// decision, an availability fallback or a shown hint) as seen by the user:
// review_state acknowledged with acknowledged_at, version + 1. An already
// acknowledged item is left unchanged. Re-evaluations keep the
// acknowledgement while the item stays the same. ifVersion,
// when set, must equal the row's version (0 without a row), else
// ErrValueDecisionVersion; a metric without an item returns
// ErrValueNothingToAcknowledge.
func (db *DB) AcknowledgeActivityValueDecision(ctx context.Context, activityID string, m valuecheck.Metric, ifVersion *int) error {
	if _, err := valueMetricSources(m); err != nil {
		return err
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin acknowledge: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var review *string
	version := 0
	err = tx.QueryRow(ctx, `
		SELECT review_state, version FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = $2
		FOR UPDATE`, activityID, string(m)).Scan(&review, &version)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("load value decision: %w", err)
	}
	if err := checkValueDecisionVersion(ifVersion, version); err != nil {
		return err
	}
	if !exists || review == nil {
		return ErrValueNothingToAcknowledge
	}
	if *review == valueReviewAcknowledged {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activity_value_decisions
		SET review_state = 'acknowledged', acknowledged_at = now(), version = version + 1
		WHERE activity_id = $1 AND metric = $2`, activityID, string(m)); err != nil {
		return fmt.Errorf("acknowledge value decision: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit acknowledge: %w", err)
	}
	return nil
}

// Reasons of DEMAvailability.Reason, first match wins.
const (
	DEMReasonCapabilityUnavailable = "capability_unavailable"
	DEMReasonNotChecked            = "not_checked"
	DEMReasonNoGPS                 = "no_gps"
	DEMReasonNoOriginalFile        = "no_original_file"
	DEMReasonCoveragePartial       = "coverage_partial"
	DEMReasonCoverageNone          = "coverage_none"
)

// DEMAvailability says whether the elevation model can be selected as the
// elevation source of an activity, and why not.
type DEMAvailability struct {
	Available bool `json:"available"`
	// Applied: the stored altitude is elevation model altitude.
	Applied     bool     `json:"applied"`
	Reason      string   `json:"reason,omitempty"`
	CoveragePct *float64 `json:"coverage_pct,omitempty"`
}

// ActivityValueTransition is the pending or failed transition of a metric
// (activity_value_transitions).
type ActivityValueTransition struct {
	// TargetSource is the requested source, null for a request to clear
	// the decision (Clear).
	TargetSource *valuecheck.Source `json:"target_source"`
	Clear        bool               `json:"clear"`
	// State is pending or failed; FailedCode names the failure.
	State       string    `json:"state"`
	FailedCode  *string   `json:"failed_code"`
	RequestedAt time.Time `json:"requested_at"`
	// Split is set while the transition is a split of the activity in one
	// step (restore the recorded altitude, split, apply the elevation model
	// to the first part again).
	Split *ActivityValueTransitionSplit `json:"split,omitempty"`
}

// ActivityValueTransitionSplit is the split point and the id the second
// part gets (it exists once the split step ran).
type ActivityValueTransitionSplit struct {
	SplitAt       time.Time `json:"split_at"`
	NewActivityID string    `json:"new_activity_id"`
	// Done: the split step ran (SplitDoneTx), so part 2 exists unless it
	// was deleted since. A failed transition with Done set failed after
	// the split, while applying the elevation model to part 1 again.
	Done bool `json:"done"`
}

// activityValueTransitionTx is activityValueTransition with Split.Done
// read in q.
func activityValueTransitionTx(ctx context.Context, q Querier, activityID string, st ValueTransitionState) (*ActivityValueTransition, error) {
	out := activityValueTransition(st)
	if out.Split != nil {
		done, err := SplitDoneTx(ctx, q, activityID, out.Split.NewActivityID)
		if err != nil {
			return nil, err
		}
		out.Split.Done = done
	}
	return out, nil
}

// derivedRecomputePendingTx reports whether the activity has a row in the
// derived recompute queue, for a derived recompute or a re-check (a failed
// attempt keeps the row until FinishDerivedRecompute drops it). A row that waits
// for retry_at after its last attempt does not count.
func derivedRecomputePendingTx(ctx context.Context, q Querier, activityID string) (bool, error) {
	var pending bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM activity_derived_recompute_queue
			WHERE activity_id = $1 AND (retry_at IS NULL OR retry_at <= now()))`,
		activityID).Scan(&pending); err != nil {
		return false, fmt.Errorf("read derived recompute queue: %w", err)
	}
	return pending, nil
}

// ValueCheckStatus is the part of the value check that changes while a
// value transition or a derived recompute runs. It is cheap to read (no
// check, no coverage) and meant for polling; a change of it tells the
// client to read the full value check again.
type ValueCheckStatus struct {
	RecomputePending bool                               `json:"recompute_pending"`
	Metrics          map[valuecheck.Metric]MetricStatus `json:"metrics"`
}

// MetricStatus is the decision row version and the pending or failed
// transition of one metric.
type MetricStatus struct {
	// Version is the decision row's version (0 without a row).
	Version    int                      `json:"version"`
	Transition *ActivityValueTransition `json:"transition"`
}

// GetValueCheckStatus reads the value check status of an activity in one
// read-only repeatable-read transaction: the decision versions, the value
// transitions (with Split.Done) and the derived recompute queue row. Every
// governed metric has an entry. ErrActivityNotFound for a missing
// activity, ErrValueCheckNotApplicable for a multisport parent.
func (db *DB) GetValueCheckStatus(ctx context.Context, activityID string) (*ValueCheckStatus, error) {
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin value check status read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := requireValueCheckTargetTx(ctx, tx, activityID); err != nil {
		return nil, err
	}
	out := &ValueCheckStatus{Metrics: make(map[valuecheck.Metric]MetricStatus, len(valueMetrics))}
	for _, m := range valueMetrics {
		out.Metrics[m] = MetricStatus{}
	}
	rows, err := tx.Query(ctx, `
		SELECT metric, version FROM activity_value_decisions WHERE activity_id = $1`, activityID)
	if err != nil {
		return nil, fmt.Errorf("read value decision versions: %w", err)
	}
	for rows.Next() {
		var metric string
		var version int
		if err := rows.Scan(&metric, &version); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read value decision versions: %w", err)
		}
		if ms, ok := out.Metrics[valuecheck.Metric(metric)]; ok {
			ms.Version = version
			out.Metrics[valuecheck.Metric(metric)] = ms
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read value decision versions: %w", err)
	}
	transitions, err := ValueTransitionStates(ctx, tx, activityID)
	if err != nil {
		return nil, err
	}
	for m, st := range transitions {
		ms, ok := out.Metrics[m]
		if !ok {
			continue
		}
		if ms.Transition, err = activityValueTransitionTx(ctx, tx, activityID, st); err != nil {
			return nil, err
		}
		out.Metrics[m] = ms
	}
	if out.RecomputePending, err = derivedRecomputePendingTx(ctx, tx, activityID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit value check status read: %w", err)
	}
	return out, nil
}

func activityValueTransition(st ValueTransitionState) *ActivityValueTransition {
	out := &ActivityValueTransition{Clear: st.Clear, State: st.State, RequestedAt: st.RequestedAt}
	if !st.Clear {
		src := st.Target
		out.TargetSource = &src
	}
	if st.FailedCode != "" {
		code := st.FailedCode
		out.FailedCode = &code
	}
	if st.Split != nil {
		out.Split = &ActivityValueTransitionSplit{SplitAt: st.Split.At, NewActivityID: st.Split.NewActivityID}
	}
	return out
}

// demFailureReasons are the failed_code values of a dem transition that
// describe the activity and the loaded tiles; they stay the elevation
// model's reason while the stored stream and the tiles are unchanged.
var demFailureReasons = map[string]bool{
	DEMReasonCoveragePartial: true,
	DEMReasonNoGPS:           true,
	DEMReasonNoOriginalFile:  true,
}

// OriginalFormatCarriesStreams reports whether a stored original of the
// format carries stream points (the formats a switch-back from the
// elevation model can restore the recorded altitude from).
func OriginalFormatCarriesStreams(format string) bool {
	switch format {
	case "fit", "gpx", "tcx":
		return true
	}
	return false
}

// DEMAvailabilityFacts are the stored facts the availability of the
// elevation model depends on besides the capability and the coverage.
type DEMAvailabilityFacts struct {
	// Applied: the stored altitude is elevation model altitude
	// (StoredAltitudeIsDEMTx).
	Applied bool
	// HasOriginal: an original file is stored whose format label carries
	// stream points (OriginalFormatCarriesStreams); the file itself is not
	// read.
	HasOriginal bool
	// StreamsRev is the activity's streams_rev.
	StreamsRev int64
	// FailureCode and FailureCoveragePct are those of the last failed dem
	// transition while it is current: its streams_rev and tile fingerprint
	// equal the activity's and the loaded tiles' ("" otherwise).
	FailureCode        string
	FailureCoveragePct *float64
}

// GetDEMAvailabilityFacts reads the DEMAvailabilityFacts of an activity.
// The tile fingerprint is read only when a failed dem transition is
// stored. Inside a write the caller holds the activity's stream lock.
func GetDEMAvailabilityFacts(ctx context.Context, q Querier, activityID string) (DEMAvailabilityFacts, error) {
	var f DEMAvailabilityFacts
	var hasFile bool
	var format string
	var failedCode, failedTiles *string
	var failedRev *int64
	var failedPct *float64
	err := q.QueryRow(ctx, `
		SELECT a.file_id IS NOT NULL, COALESCE(a.original_file_format, ''), a.streams_rev,
		       t.failed_code, t.failed_streams_rev, t.failed_dem_tiles, t.failed_coverage_pct
		FROM activities a
		LEFT JOIN activity_value_transitions t
		  ON t.activity_id = a.id AND t.metric = $2 AND t.target_source = $3 AND t.failed_code IS NOT NULL
		WHERE a.id = $1`,
		activityID, string(valuecheck.MetricElevation), string(valuecheck.SourceDEM)).Scan(
		&hasFile, &format, &f.StreamsRev, &failedCode, &failedRev, &failedTiles, &failedPct)
	if errors.Is(err, pgx.ErrNoRows) {
		return DEMAvailabilityFacts{}, ErrActivityNotFound
	}
	if err != nil {
		return DEMAvailabilityFacts{}, fmt.Errorf("read elevation model facts: %w", err)
	}
	f.HasOriginal = hasFile && OriginalFormatCarriesStreams(format)
	if f.Applied, err = StoredAltitudeIsDEMTx(ctx, q, activityID); err != nil {
		return DEMAvailabilityFacts{}, err
	}
	// A failure counts only with the facts it was measured on, and only
	// while they are still those of the activity and the tiles.
	if failedCode != nil && demFailureReasons[*failedCode] && failedRev != nil && *failedRev == f.StreamsRev && failedTiles != nil {
		tiles, err := DEMTileFingerprint(ctx, q)
		if err != nil {
			return DEMAvailabilityFacts{}, err
		}
		if tiles == *failedTiles {
			f.FailureCode, f.FailureCoveragePct = *failedCode, failedPct
		}
	}
	return f, nil
}

// DEMUnavailableError refuses a request for the elevation model source:
// Reason is a DEMAvailability reason (no_original_file, or the current
// failure of the last dem transition) and CoveragePct its coverage.
type DEMUnavailableError struct {
	Reason      string
	CoveragePct *float64
}

func (e *DEMUnavailableError) Error() string {
	return "elevation model unavailable: " + e.Reason
}

// ValueRequestOptions are facts of a value decision request the caller
// determines before the stream lock.
type ValueRequestOptions struct {
	// OriginalReadable: the activity's original file can be read (a
	// storage check). Consulted for a distance file or clear request while
	// the stored file distance is unknown, which re-reads the original.
	OriginalReadable bool
	// QueueDistanceGPS: a distance gps decision runs on the
	// value_transition worker instead of at once.
	QueueDistanceGPS bool
	// Bulk: the request is part of a batch (a bulk value action); passed
	// to ApplyActivityTotalsTx as TotalsOptions.Bulk.
	Bulk bool
}

// RequestResult is the outcome of RequestActivityValueDecision.
type RequestResult struct {
	// Queued: the request was recorded as a transition; the caller starts
	// the user's value_transition job (InsertValueTransitionJob) and wakes
	// the lease runner.
	Queued bool
	// Change is the change of a request applied at once, or of the first
	// check a queued request stored for an activity without decision rows
	// (empty when nothing changed).
	Change TotalsChange
}

// RequestActivityValueDecision records the user's decision ud for one
// metric under the activity's stream lock, either at once or as a value
// transition for the user's job:
//
//   - elevation dem: stored altitude already elevation model altitude →
//     nothing to do; no original with stream points → DEMUnavailableError
//     no_original_file; a failed dem transition that is still current
//     (same streams_rev and tiles) → DEMUnavailableError with its reason
//     (a new tile or stream write lifts it); else queued;
//   - elevation file, recording or clear while the stored altitude is
//     elevation model altitude → the switch-back is queued; without an
//     original with stream points ErrRecordedAltitudeUnrestorable;
//   - distance file or clear while the stored file distance is unknown →
//     queued (the worker re-reads the original); without
//     opt.OriginalReadable ErrDistanceFileUnrestorable;
//   - distance gps with opt.QueueDistanceGPS → queued;
//   - revert (UserDecision.Revert) → applied at once; a metric without an
//     automatic decision (origin auto, no fallback, known file value) gets
//     ErrValueNothingToRevert before anything changes;
//   - anything else is applied at once (ApplyActivityTotalsTx), then
//     AfterTotalsChange runs.
//
// Every branch that does not queue cancels the metric's pending or failed
// transition: the request is the user's latest. Queuing or cancelling a
// transition bumps the metric's version, so a request with the version
// read before gets ErrValueDecisionVersion; an activity without decision
// rows first gets its check stored (version 1) when a request is queued. An elevation request while
// a split in one step of the activity is pending or running changes nothing
// and returns ErrValueSplitInProgress (checked first). ud.IfVersion is checked
// against the stored version first (ErrValueDecisionVersion), so a stale
// request queues nothing. ErrValueCheckNotApplicable for a multisport
// parent, ErrInvalidValueDecision for a source the metric does not take;
// the errors of ApplyActivityTotalsTx. A failure of AfterTotalsChange is
// returned with the committed change (Change.ActivityID set).
func (db *DB) RequestActivityValueDecision(ctx context.Context, activityID, userID string, ud UserDecision, opt ValueRequestOptions) (RequestResult, error) {
	sources, err := valueMetricSources(ud.Metric)
	if err != nil {
		return RequestResult{}, err
	}
	if !ud.Clear && !ud.Revert && !slices.Contains(sources, ud.Source) {
		return RequestResult{}, fmt.Errorf("%w: source %q for %s", ErrInvalidValueDecision, ud.Source, ud.Metric)
	}
	var res RequestResult
	err = db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		res = RequestResult{}
		if err := requireValueCheckTargetTx(ctx, tx, activityID); err != nil {
			return err
		}
		// Before the version check: a pending split is the reason the
		// request cannot run, whatever the request's version.
		if err := requireNoPendingSplitTx(ctx, tx, activityID, ud.Metric); err != nil {
			return err
		}
		version, fileUnknown, rowExists := 0, false, true
		var origin, reason string
		err := tx.QueryRow(ctx, `
			SELECT version, file_origin IS NULL, COALESCE(origin, ''), COALESCE(reason_code, '')
			FROM activity_value_decisions
			WHERE activity_id = $1 AND metric = $2`,
			activityID, string(ud.Metric)).Scan(&version, &fileUnknown, &origin, &reason)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			rowExists = false
		case err != nil:
			return fmt.Errorf("read value decision: %w", err)
		}
		if err := checkValueDecisionVersion(ud.IfVersion, version); err != nil {
			return err
		}
		if ud.Revert && (valuecheck.DecisionOrigin(origin) != valuecheck.OriginAuto || isValueFallbackReason(reason) || fileUnknown) {
			// Only an automatic decision is taken back, never the user's
			// own (a carried-over legacy correction included) or a device
			// rule's. An automatic decision always has a known file value
			// (the check needs it to find the file impossible); file_origin
			// is NULL only on carried-over rows. Should one lack it anyway,
			// nothing changes: the file value it would restore is not known,
			// and turning the revert into the user's file decision would
			// close the finding.
			return fmt.Errorf("%w: %s", ErrValueNothingToRevert, ud.Metric)
		}
		target := ud.Source
		if ud.Clear {
			target = ""
		}
		queue, err := classifyValueRequestTx(ctx, tx, activityID, ud, fileUnknown, opt)
		if err != nil {
			return err
		}
		if queue == requestQueue {
			res.Queued = true
			if err := EnqueueValueTransitionTx(ctx, tx, activityID, userID, ud.Metric, target); err != nil {
				return err
			}
			if rowExists {
				return bumpValueDecisionVersionTx(ctx, tx, activityID, ud.Metric)
			}
			// The decision row carries the version that guards the
			// transition: an activity never checked gets its rows (the
			// check under the policy, as the transition's own write will
			// store them) and with them version 1.
			res.Change, err = db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{Bulk: opt.Bulk})
			return err
		}
		hadTransition, err := valueTransitionExistsTx(ctx, tx, activityID, ud.Metric)
		if err != nil {
			return err
		}
		if err := CancelValueTransitionTx(ctx, tx, activityID, ud.Metric); err != nil {
			return err
		}
		if queue == requestApply {
			if res.Change, err = db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{UserDecision: &ud, Bulk: opt.Bulk}); err != nil {
				return err
			}
		}
		if hadTransition {
			// The removed transition is a change of the metric's state even
			// when the decision row stays the same.
			return bumpValueDecisionVersionTx(ctx, tx, activityID, ud.Metric)
		}
		return nil
	})
	if err != nil {
		return RequestResult{}, err
	}
	if res.Change.ActivityID != "" {
		if err := db.AfterTotalsChange(ctx, res.Change); err != nil {
			return res, err
		}
	}
	return res, nil
}

// bumpValueDecisionVersionTx raises the version of the metric's decision
// row (if any) without changing its content: queuing, cancelling or
// dismissing a value transition changes the metric's state, so a request
// with the version read before must get ErrValueDecisionVersion.
func bumpValueDecisionVersionTx(ctx context.Context, tx pgx.Tx, activityID string, m valuecheck.Metric) error {
	if _, err := tx.Exec(ctx, `
		UPDATE activity_value_decisions SET version = version + 1, updated_at = now()
		WHERE activity_id = $1 AND metric = $2`, activityID, string(m)); err != nil {
		return fmt.Errorf("bump value decision version: %w", err)
	}
	return nil
}

// valueTransitionExistsTx reports whether the metric of the activity has a
// pending or failed value transition.
func valueTransitionExistsTx(ctx context.Context, tx pgx.Tx, activityID string, m valuecheck.Metric) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM activity_value_transitions WHERE activity_id = $1 AND metric = $2)`,
		activityID, string(m)).Scan(&exists); err != nil {
		return false, fmt.Errorf("read value transition: %w", err)
	}
	return exists, nil
}

// ErrValueTransitionPending refuses to dismiss a value transition that is
// still pending or running: only a failed one can be dismissed.
var ErrValueTransitionPending = errors.New("value transition still pending")

// DismissFailedValueTransition removes the metric's failed value
// transition under the activity's stream lock and bumps the metric's
// version; the decision, the totals and the stored streams stay as they
// are. ifVersion, when set, must equal the stored version (0 without a
// row), else ErrValueDecisionVersion. No transition: nothing to do (nil).
// A pending split in one step returns *SplitInProgressError, any other
// pending transition ErrValueTransitionPending. ErrActivityNotFound and
// ErrValueCheckNotApplicable as RequestActivityValueDecision.
func (db *DB) DismissFailedValueTransition(ctx context.Context, activityID string, m valuecheck.Metric, ifVersion *int) error {
	if _, err := valueMetricSources(m); err != nil {
		return err
	}
	return db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		if err := requireValueCheckTargetTx(ctx, tx, activityID); err != nil {
			return err
		}
		version := 0
		err := tx.QueryRow(ctx, `
			SELECT version FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`,
			activityID, string(m)).Scan(&version)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read value decision: %w", err)
		}
		if err := checkValueDecisionVersion(ifVersion, version); err != nil {
			return err
		}
		var failed bool
		var splitAt *time.Time
		var splitID *string
		err = tx.QueryRow(ctx, `
			SELECT failed_code IS NOT NULL, split_at, split_activity_id::text
			FROM activity_value_transitions WHERE activity_id = $1 AND metric = $2
			FOR UPDATE`, activityID, string(m)).Scan(&failed, &splitAt, &splitID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("read value transition: %w", err)
		}
		if !failed {
			if ps := transitionSplit(splitAt, splitID); ps != nil {
				return &SplitInProgressError{Split: *ps}
			}
			return ErrValueTransitionPending
		}
		// The row is locked and failed: no split to keep.
		if err := deleteValueTransitionTx(ctx, tx, activityID, m); err != nil {
			return err
		}
		return bumpValueDecisionVersionTx(ctx, tx, activityID, m)
	})
}

// How RequestActivityValueDecision carries out a request.
type requestRoute int

const (
	requestApply     requestRoute = iota // ApplyActivityTotalsTx at once
	requestQueue                         // a value transition for the worker
	requestFulfilled                     // already in effect, nothing to write
)

// classifyValueRequestTx decides the route of a request (see
// RequestActivityValueDecision). The caller holds the stream lock;
// fileUnknown is the stored decision row's NULL file_origin.
func classifyValueRequestTx(ctx context.Context, tx pgx.Tx, activityID string, ud UserDecision, fileUnknown bool, opt ValueRequestOptions) (requestRoute, error) {
	if ud.Revert {
		// Taking back an automatic decision whose file value is known
		// changes no stored stream: an automatic decision is never dem.
		return requestApply, nil
	}
	switch ud.Metric {
	case valuecheck.MetricElevation:
		facts, err := GetDEMAvailabilityFacts(ctx, tx, activityID)
		if err != nil {
			return requestApply, err
		}
		if !ud.Clear && ud.Source == valuecheck.SourceDEM {
			switch {
			case facts.Applied:
				return requestFulfilled, nil
			case !facts.HasOriginal:
				return requestApply, &DEMUnavailableError{Reason: DEMReasonNoOriginalFile}
			case facts.FailureCode != "":
				return requestApply, &DEMUnavailableError{Reason: facts.FailureCode, CoveragePct: facts.FailureCoveragePct}
			}
			return requestQueue, nil
		}
		// A group elevation is offered only over recorded altitude: on DEM
		// altitude the apply path refuses it as unavailable.
		if facts.Applied && (ud.Clear || ud.Source != valuecheck.SourceGroup) {
			if !facts.HasOriginal {
				return requestApply, ErrRecordedAltitudeUnrestorable
			}
			return requestQueue, nil
		}
	case valuecheck.MetricDistance:
		if ud.Clear || ud.Source == valuecheck.SourceFile {
			if fileUnknown {
				if !opt.OriginalReadable {
					return requestApply, ErrDistanceFileUnrestorable
				}
				return requestQueue, nil
			}
		} else if ud.Source == valuecheck.SourceGPS && opt.QueueDistanceGPS {
			return requestQueue, nil
		}
	}
	return requestApply, nil
}
