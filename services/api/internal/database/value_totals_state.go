package database

import (
	"maps"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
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

// Review states of activity_value_decisions.review_state ("" = NULL).
const (
	valueReviewOpen         = "open"
	valueReviewAcknowledged = "acknowledged"
)

var valueMetrics = []valuecheck.Metric{
	valuecheck.MetricDistance, valuecheck.MetricElevation, valuecheck.MetricMovingTime,
}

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

// dropAutomaticDecisions removes auto and device_rule decisions (a
// replaced file is judged afresh); user decisions stay.
func (st *totalsState) dropAutomaticDecisions() {
	for m, d := range st.Decisions {
		if d != nil && d.Origin != valuecheck.OriginUser {
			delete(st.Decisions, m)
		}
	}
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
