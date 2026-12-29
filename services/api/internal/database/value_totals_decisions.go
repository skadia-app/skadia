package database

import (
	"errors"
	"fmt"
	"slices"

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

// candidateAvailable reports whether the decided source has a candidate:
// file always, every other source when the check offers it (gps without
// fixes, a sibling that is gone or no longer a group candidate, recording
// while the altitude is DEM, and every source of an unchecked metric have
// none).
func candidateAvailable(mr *valuecheck.MetricResult, d *valueDecision) bool {
	return d.Source == valuecheck.SourceFile || decisionCandidate(mr, d) != nil
}
