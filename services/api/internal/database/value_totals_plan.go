package database

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ValueTotalsPlan is what a re-evaluation of an activity's stored totals
// (ApplyActivityTotals without new file values) would decide, in full: the
// check result and, per metric, the stored and the planned decision.
type ValueTotalsPlan struct {
	// IsParent: a multisport parent; nothing is planned.
	IsParent bool
	// Result is the check result the plan rests on.
	Result *valuecheck.Result
	// AutoCorrection is the user's auto-correction setting the plan used.
	AutoCorrection bool
	// RecordingDeviceID is the activity's recording device ("" = none).
	RecordingDeviceID string
	Metrics           map[valuecheck.Metric]ValueMetricPlan
}

// ValueMetricPlan is the planned outcome of one metric.
type ValueMetricPlan struct {
	// FileValue and FileOrigin are the stored file value and its origin
	// ("" = unknown).
	FileValue  *float64
	FileOrigin model.TotalsOrigin
	// FileElapsedFallback: the file moving time is a platform's elapsed
	// time and is checked as absent.
	FileElapsedFallback bool
	// Policy is the recording device's rule for the metric ("" = none).
	Policy valuecheck.DevicePolicy
	// Stored is the stored decision, Decision the planned one (nil = none).
	Stored, Decision *ActivityValueDecision
	// Effective is the source whose value would apply; Fallback marks a
	// decided source without a candidate (the file value applies).
	Effective valuecheck.Source
	Fallback  bool
	// EffectiveValue is the value that would apply (nil = the stored
	// columns stay).
	EffectiveValue *float64
	Verdict        valuecheck.Verdict
	ReasonCode     string
	Hint           valuecheck.HintVisibility
	// Review is the planned review state ("" = none).
	Review string
}

// PlanActivityTotalsTx plans the re-evaluation of an activity's stored
// totals inside tx without writing anything: no locks, no cache write, no
// decision or column change, so a READ ONLY transaction works.
func PlanActivityTotalsTx(ctx context.Context, tx pgx.Tx, activityID string) (ValueTotalsPlan, error) {
	var out ValueTotalsPlan
	p, err := prepareActivityTotalsTx(ctx, tx, activityID, TotalsOptions{}, preparePreview)
	if err != nil {
		return out, err
	}
	if p.Act.IsParent {
		out.IsParent = true
		return out, nil
	}
	out.Result = p.Result
	out.AutoCorrection = p.Settings.AutoCorrection
	out.RecordingDeviceID = p.Act.RecordingDeviceID
	out.Metrics = make(map[valuecheck.Metric]ValueMetricPlan, len(valueMetrics))
	for _, m := range valueMetrics {
		mp := p.Plan.Metrics[m]
		f := p.State.File.metric(m)
		mo := ValueMetricPlan{
			FileValue:  f.Value,
			FileOrigin: f.Origin,
			Policy:     p.Policy[m],
			Stored:     decisionView(p.State.Rows[m].Decision),
		}
		if m == valuecheck.MetricMovingTime {
			mo.FileElapsedFallback = p.State.File.MovingTimeIsElapsedFallback
		}
		if mp != nil {
			mo.Decision = decisionView(mp.Decision)
			mo.Effective, mo.Fallback = mp.Effective, mp.Fallback
			if !mp.KeepColumns {
				mo.EffectiveValue = mp.Value
			}
			mo.Verdict, mo.ReasonCode, mo.Hint, mo.Review = mp.Verdict, mp.ReasonCode, mp.Hint, mp.Review
		}
		out.Metrics[m] = mo
	}
	return out, nil
}

func decisionView(d *valueDecision) *ActivityValueDecision {
	if d == nil {
		return nil
	}
	return &ActivityValueDecision{
		Source:           d.Source,
		Origin:           d.Origin,
		SourceActivityID: d.SourceActivityID,
		RuleDeviceID:     d.RuleDeviceID,
	}
}
