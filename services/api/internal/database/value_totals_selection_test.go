package database

import (
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestMetricPlanStages(t *testing.T) {
	auto := &valueDecision{Source: valuecheck.SourceGPS, Origin: valuecheck.OriginAuto}
	user := &valueDecision{Source: valuecheck.SourceGPS, Origin: valuecheck.OriginUser}
	checked := &valuecheck.MetricResult{
		Verdict: valuecheck.VerdictImpossible, Replacement: valuecheck.SourceGPS,
		Candidates: []valuecheck.Candidate{{Source: valuecheck.SourceGPS, Value: 1100}},
	}
	for _, tc := range []struct {
		name                                  string
		row                                   valueRow
		existing                              *valueDecision
		result                                *valuecheck.MetricResult
		policy                                valuecheck.DevicePolicy
		automatic                             bool
		changed, unknownFile, elapsedFallback bool
		metric                                valuecheck.Metric
		want                                  metricPlan
	}{
		{
			name: "unchecked file", want: metricPlan{Effective: valuecheck.SourceFile, Value: new(1000.0), Hint: valuecheck.HintNone},
		},
		{
			name: "unchecked applied decision", existing: auto,
			row:  valueRow{Exists: true, Decision: auto, AppliedValue: new(1200.0), Verdict: valuecheck.VerdictImpossible, ReviewState: valueReviewAcknowledged},
			want: metricPlan{Decision: auto, Effective: valuecheck.SourceGPS, Value: new(1200.0), Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintNone, Review: valueReviewAcknowledged},
		},
		{
			name: "automatic correction", result: checked, automatic: true,
			want: metricPlan{Decision: auto, Effective: valuecheck.SourceGPS, Value: new(1100.0), Checked: true, Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "device rule records device", result: checked, policy: valuecheck.PolicyStrict,
			want: metricPlan{Decision: &valueDecision{Source: valuecheck.SourceGPS, Origin: valuecheck.OriginDeviceRule, RuleDeviceID: "test-device"}, Effective: valuecheck.SourceGPS, Value: new(1100.0), Checked: true, Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "disabled correction keeps file hint", result: checked,
			want: metricPlan{Effective: valuecheck.SourceFile, Value: new(1000.0), Checked: true, Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintShown, Review: valueReviewOpen},
		},
		{
			name: "existing correction survives disabled switch", result: checked, existing: auto,
			want: metricPlan{Decision: auto, Effective: valuecheck.SourceGPS, Value: new(1100.0), Checked: true, Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "chosen source returns", result: checked, existing: user,
			row:  valueRow{Exists: true, Decision: user, ReasonCode: valueReasonSourceUnavailable, ReviewState: valueReviewOpen},
			want: metricPlan{Decision: user, Effective: valuecheck.SourceGPS, Value: new(1100.0), Checked: true, Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintNone, Review: valueReviewAcknowledged},
		},
		{
			name: "chosen source unavailable", result: &valuecheck.MetricResult{Verdict: valuecheck.VerdictUnknown}, existing: user,
			want: metricPlan{Decision: user, Effective: valuecheck.SourceFile, Value: new(1000.0), Fallback: true, Checked: true, Verdict: valuecheck.VerdictUnknown, ReasonCode: valueReasonSourceUnavailable, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "unchecked fallback keeps acknowledgement", existing: user,
			row:  valueRow{Exists: true, Decision: user, AppliedValue: new(900.0), ReasonCode: valueReasonSourceUnavailable, ReviewState: valueReviewAcknowledged},
			want: metricPlan{Decision: user, Effective: valuecheck.SourceFile, Value: new(1000.0), Fallback: true, ReasonCode: valueReasonSourceUnavailable, Hint: valuecheck.HintNone, Review: valueReviewAcknowledged},
		},
		{
			name: "unchecked fallback without applied value still uses file", existing: user,
			row:  valueRow{Exists: true, Decision: user, ReasonCode: valueReasonSourceUnavailable, ReviewState: valueReviewOpen},
			want: metricPlan{Decision: user, Effective: valuecheck.SourceFile, Value: new(1000.0), Fallback: true, ReasonCode: valueReasonSourceUnavailable, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "unknown file retains columns", unknownFile: true,
			want: metricPlan{Effective: valuecheck.SourceFile, KeepColumns: true, Hint: valuecheck.HintNone},
		},
		{
			name: "reverted automatic correction stays reverted", result: checked, automatic: true,
			row:  valueRow{ReasonParams: map[string]float64{valueParamAutoReverted: 1}},
			want: metricPlan{Effective: valuecheck.SourceFile, Value: new(1000.0), Checked: true, Verdict: valuecheck.VerdictImpossible, ReasonParams: map[string]float64{valueParamAutoReverted: 1}, Hint: valuecheck.HintShown, Review: valueReviewOpen},
		},
		{
			name: "changed file clears revert marker", result: checked, automatic: true, changed: true,
			row:  valueRow{ReasonParams: map[string]float64{valueParamAutoReverted: 1}},
			want: metricPlan{Decision: auto, Effective: valuecheck.SourceGPS, Value: new(1100.0), Checked: true, Verdict: valuecheck.VerdictImpossible, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "retained migration marker", result: checked, existing: auto,
			row:  valueRow{Decision: auto, ReasonCode: valueReasonMigrated},
			want: metricPlan{Decision: auto, Effective: valuecheck.SourceGPS, Value: new(1100.0), Checked: true, Verdict: valuecheck.VerdictImpossible, ReasonParams: map[string]float64{valueParamMigrated: 1}, Hint: valuecheck.HintNone, Review: valueReviewOpen},
		},
		{
			name: "elapsed moving time marker", metric: valuecheck.MetricMovingTime, elapsedFallback: true,
			want: metricPlan{Effective: valuecheck.SourceFile, Value: new(1000.0), ReasonParams: map[string]float64{valueParamFileElapsedFallback: 1}, Hint: valuecheck.HintNone},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.metric
			if m == "" {
				m = valuecheck.MetricDistance
			}
			st := totalsState{Rows: map[valuecheck.Metric]valueRow{m: tc.row}, RecordingDeviceID: "test-device"}
			*st.File.metric(m) = fileMetric{Value: new(1000.0), Origin: model.OriginDeviceSession, Changed: tc.changed}
			if tc.unknownFile {
				*st.File.metric(m) = fileMetric{}
			}
			st.File.MovingTimeIsElapsedFallback = tc.elapsedFallback
			got := planMetric(st, m, tc.existing, tc.result, tc.policy, totalsSettings{AutoCorrection: tc.automatic})
			if !reflect.DeepEqual(*got, tc.want) {
				t.Fatalf("plan = %+v, want %+v", *got, tc.want)
			}
		})
	}
}
