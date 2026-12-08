package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Errors of the value decision API besides those of ApplyActivityTotals.
var (
	// ErrValueDEMTransition: the request would set the dem elevation source
	// or move the elevation away from a stored dem decision. Both need the
	// DEM rewrite or the switch-back job; until those exist the decision
	// API refuses them and DEM stays on the elevation correction endpoints
	// (Ruling R26).
	ErrValueDEMTransition = errors.New("value decision dem transition unsupported")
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
	// replaces or drops for this activity (empty when it serves stored
	// values); the same names as the X-Derived-Fields header.
	DerivedFields    []string            `json:"derived_fields"`
	AlgorithmVersion int                 `json:"algorithm_version"`
	Distance         ActivityValueMetric `json:"distance"`
	Elevation        ActivityValueMetric `json:"elevation"`
	MovingTime       ActivityValueMetric `json:"moving_time"`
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
	out.DerivedFields = srcs[activityID].DerivedFields()
	if out.DerivedFields == nil {
		out.DerivedFields = []string{}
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
		_, err = sp.Exec(ctx, `SELECT set_config('lock_timeout', '200ms', true)`)
	}
	if err == nil {
		err = cache.Put(ctx, sp, activityID, userID, hash, res)
	}
	if err == nil {
		_, err = sp.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`, prevTimeout)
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
		*out.Metric(m) = valueMetricState(st, m, row, p.Result)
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

func valueMetricState(st totalsState, m valuecheck.Metric, row valueRow, res *valuecheck.Result) ActivityValueMetric {
	out := ActivityValueMetric{EffectiveSource: valuecheck.SourceFile, Candidates: []valuecheck.Candidate{}}
	if res != nil {
		mr := resultMetric(res, m)
		e := mr.Eligibility
		out.Eligibility = &e
		if mr.Candidates != nil {
			out.Candidates = mr.Candidates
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

// SetActivityValueDecision sets (or, with ud.Clear, removes) the user's
// decision for one metric through ApplyActivityTotals, under the stream
// lock, and runs AfterTotalsChange. Besides the errors of
// ApplyActivityTotals (ErrInvalidValueDecision, ErrValueSourceUnavailable,
// ErrValueDecisionVersion) it returns ErrValueDEMTransition for a dem
// request and for any elevation request while the stored elevation
// decision is dem (Ruling R26), and ErrValueCheckNotApplicable for a
// multisport parent.
func (db *DB) SetActivityValueDecision(ctx context.Context, activityID string, ud UserDecision) (TotalsChange, error) {
	if ud.Metric == valuecheck.MetricElevation && !ud.Clear && ud.Source == valuecheck.SourceDEM {
		return TotalsChange{}, ErrValueDEMTransition
	}
	var ch TotalsChange
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var parent bool
		var elevSource *string
		if err := tx.QueryRow(ctx, `
			SELECT `+multisportParentSQL+`,
			       (SELECT d.source FROM activity_value_decisions d
			        WHERE d.activity_id = a.id AND d.metric = 'elevation')
			FROM activities a WHERE a.id = $1`, activityID).Scan(&parent, &elevSource); err != nil {
			return fmt.Errorf("load value decision target: %w", err)
		}
		if parent {
			return ErrValueCheckNotApplicable
		}
		// Every writer of a dem decision holds the stream lock, so the
		// stored source cannot change before ApplyActivityTotalsTx.
		if ud.Metric == valuecheck.MetricElevation && elevSource != nil && *elevSource == string(valuecheck.SourceDEM) {
			return ErrValueDEMTransition
		}
		// A synchronous decision is the user's latest request: it replaces
		// a queued transition of the metric.
		if err := CancelValueTransitionTx(ctx, tx, activityID, ud.Metric); err != nil {
			return err
		}
		var err error
		ch, err = db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{UserDecision: &ud})
		return err
	})
	if err != nil {
		return TotalsChange{}, err
	}
	if err := db.AfterTotalsChange(ctx, ch); err != nil {
		return ch, err
	}
	return ch, nil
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
	if _, ok := validValueSources[m]; !ok {
		return fmt.Errorf("%w: metric %q", ErrInvalidValueDecision, m)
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
	if ifVersion != nil && *ifVersion != version {
		return fmt.Errorf("%w: have %d, stored %d", ErrValueDecisionVersion, *ifVersion, version)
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
