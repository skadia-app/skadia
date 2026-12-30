package database

import (
	"maps"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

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
		p.selectDecision(mr, policy, settings.AutoCorrection && !reverted, st.RecordingDeviceID)
	} else if !file.Changed {
		// Not checked: the stored verdict still describes the stored file
		// values.
		p.Verdict, p.ReasonCode, p.ReasonParams = row.Verdict, row.ReasonCode, cloneParams(row.ReasonParams)
		if isValueFallbackReason(row.ReasonCode) {
			p.ReasonCode = ""
		}
	}

	p.resolveValues(row, file, mr)
	if p.Fallback && !isValueFallbackReason(p.ReasonCode) {
		p.ReasonCode = valueReasonSourceUnavailable
		if m == valuecheck.MetricElevation && p.Decision.Source == valuecheck.SourceDEM && !st.altitudeIsDEM() {
			p.ReasonCode = valueReasonDEMUnavailable
		}
	}
	p.retainMarkers(
		row.migrated() && row.Decision.equal(p.Decision) && !userDecides,
		m == valuecheck.MetricMovingTime && st.File.MovingTimeIsElapsedFallback,
		reverted && p.Decision == nil,
	)
	p.Review = reviewState(row, p)
	return p
}

// selectDecision applies the checked source policy before resolving its value.
func (p *metricPlan) selectDecision(mr *valuecheck.MetricResult, policy valuecheck.DevicePolicy, autoCorrection bool, deviceID string) {
	var ex *valuecheck.Decision
	if p.Decision != nil {
		ex = &valuecheck.Decision{Origin: p.Decision.Origin, Source: p.Decision.Source}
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
		GlobalSwitch: autoCorrection || keepsAutoDecision(p.Decision, policy),
		HintOnly:     mr.Eligibility.Status == valuecheck.EligibilityHintOnly,
	})
	switch sel.Action {
	case valuecheck.ActionKeep:
	case valuecheck.ActionSet:
		p.Decision = &valueDecision{Source: sel.Set.Source, Origin: sel.Set.Origin}
		if sel.Set.Origin == valuecheck.OriginDeviceRule {
			p.Decision.RuleDeviceID = deviceID
		}
	default:
		p.Decision = nil
	}
	p.Checked = true
	p.Hint = sel.Hint
	p.Verdict = mr.Verdict
	p.ReasonCode = string(mr.ReasonCode)
	p.ReasonParams = cloneParams(mr.ReasonParams)
}

// resolveValues uses the chosen candidate, the stored applied value or the
// original file value, retaining columns when no effective value is known.
func (p *metricPlan) resolveValues(row valueRow, file fileMetric, mr *valuecheck.MetricResult) {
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
}

// retainMarkers carries legacy decisions and file provenance forward while
// dropping a reverted-correction marker as soon as it no longer applies.
func (p *metricPlan) retainMarkers(migrated, elapsedFallback, reverted bool) {
	delete(p.ReasonParams, valueParamAutoReverted)
	if !migrated && !elapsedFallback && !reverted {
		return
	}
	if p.ReasonParams == nil {
		p.ReasonParams = map[string]float64{}
	}
	if migrated {
		p.ReasonParams[valueParamMigrated] = 1
	}
	if elapsedFallback {
		p.ReasonParams[valueParamFileElapsedFallback] = 1
	}
	if reverted {
		p.ReasonParams[valueParamAutoReverted] = 1
	}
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
