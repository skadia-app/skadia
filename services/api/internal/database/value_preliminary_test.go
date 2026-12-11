package database

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The preliminary assessment of a metric without a decision row
// (ActivityValueMetric.Preliminary): what a re-check would store, read
// without writing. Synthetic activities of the vtEnv fixture.

// vpLegacy inserts an activity whose columns hold the file values f and
// that has no decision row, like an activity imported before the check
// existed.
func (e *vtEnv) vpLegacy(a vtAct, f *FileTotals) string {
	e.t.Helper()
	id := e.activity(a)
	e.apply(id, TotalsOptions{File: f, SkipCheck: true})
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
	return id
}

func (e *vtEnv) vpValueCheck(id string) *ActivityValueCheck {
	e.t.Helper()
	vc, err := e.db.GetActivityValueCheck(e.ctx, id)
	if err != nil || vc == nil {
		e.t.Fatalf("GetActivityValueCheck: %v %v", vc, err)
	}
	return vc
}

// vpMatchesRun asserts that the preliminary assessment equals what the
// re-check of the job stores for the metric.
func (e *vtEnv) vpMatchesRun(id string, m valuecheck.Metric, pre *ActivityValuePreliminary) {
	e.t.Helper()
	// The job's re-check of one activity.
	e.apply(id, TotalsOptions{Bulk: true})
	row := e.rows(id)[m]
	if row.Verdict != pre.Verdict || row.ReasonCode != pre.ReasonCode || !maps.Equal(row.ReasonParams, pre.ReasonParams) {
		e.t.Fatalf("%s: run stored %s/%s/%v, preliminary %s/%s/%v", m,
			row.Verdict, row.ReasonCode, row.ReasonParams, pre.Verdict, pre.ReasonCode, pre.ReasonParams)
	}
	if row.ReviewState != valueReviewOpen {
		e.t.Fatalf("%s: run review state %q, want open", m, row.ReviewState)
	}
}

func TestValueCheckPreliminary(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(false)
	ref := vtReference(t, vtDefaultHike())

	t.Run("impossible elevation gain without a row", func(t *testing.T) {
		f := vtPlausible(ref)
		f.ElevationGainM, f.ElevationLossM = new(ref.Gain*0.15), new(ref.Loss*0.15)
		id := e.vpLegacy(vtAct{}, f)
		before := e.snapshot()
		vc := e.vpValueCheck(id)
		if after := e.snapshot(); after != before {
			t.Fatalf("the read wrote:\nbefore %+v\nafter  %+v", before, after)
		}
		el := vc.Elevation
		if el.Verdict != nil || el.ReviewState != nil || el.Version != 0 {
			t.Fatalf("stored fields set without a row: %+v", el)
		}
		pre := el.Preliminary
		if pre == nil || (pre.Verdict != valuecheck.VerdictImpossible && pre.Verdict != valuecheck.VerdictImpossibleUnverified) || pre.ReasonCode == "" {
			t.Fatalf("elevation preliminary %+v, want an impossible verdict", pre)
		}
		if pre.Suggested == nil || pre.Suggested.Source != valuecheck.SourceRecording {
			t.Fatalf("elevation suggestion %+v, want recording", pre.Suggested)
		}
		if vc.Distance.Preliminary != nil || vc.MovingTime.Preliminary != nil {
			t.Fatalf("plausible metrics got a preliminary: %+v %+v", vc.Distance.Preliminary, vc.MovingTime.Preliminary)
		}
		// The run stores exactly that; with the row the preliminary is gone.
		e.vpMatchesRun(id, valuecheck.MetricElevation, pre)
		vc = e.vpValueCheck(id)
		if vc.Elevation.Preliminary != nil || vc.Elevation.Verdict == nil || *vc.Elevation.Verdict != string(pre.Verdict) {
			t.Fatalf("after the run: preliminary %+v verdict %v", vc.Elevation.Preliminary, vc.Elevation.Verdict)
		}
	})

	t.Run("plausible without a row", func(t *testing.T) {
		id := e.vpLegacy(vtAct{}, vtPlausible(ref))
		vc := e.vpValueCheck(id)
		for _, m := range valueMetrics {
			if p := vc.Metric(m).Preliminary; p != nil {
				t.Fatalf("%s: preliminary %+v for a plausible value", m, p)
			}
		}
	})

	t.Run("impossible distance with a row", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		vc := e.vpValueCheck(id)
		if vc.Distance.Preliminary != nil || vc.Distance.Verdict == nil {
			t.Fatalf("row present: preliminary %+v verdict %v", vc.Distance.Preliminary, vc.Distance.Verdict)
		}
	})

	t.Run("switch on: the auto decision the run would set", func(t *testing.T) {
		e.setSwitch(true)
		defer e.setSwitch(false)
		id := e.vpLegacy(vtAct{}, vtImpossibleDistance(ref))
		pre := e.vpValueCheck(id).Distance.Preliminary
		if pre == nil || pre.Suggested == nil || pre.Suggested.Source != valuecheck.SourceGPS {
			t.Fatalf("distance preliminary %+v, want a gps suggestion", pre)
		}
		e.vpMatchesRun(id, valuecheck.MetricDistance, pre)
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("run decided %s", vtDecision(d))
		}
	})

	t.Run("device rules", func(t *testing.T) {
		trust := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(trust, valuecheck.MetricDistance, valuecheck.PolicyTrust)
		// trust, impossible: the run shows the hint.
		id := e.vpLegacy(vtAct{deviceID: trust}, vtImpossibleDistance(ref))
		pre := e.vpValueCheck(id).Distance.Preliminary
		if pre == nil {
			t.Fatal("trust, impossible: no preliminary")
		}
		e.vpMatchesRun(id, valuecheck.MetricDistance, pre)
		// trust, notable: the run hides the hint, so nothing to show.
		id = e.vpLegacy(vtAct{deviceID: trust}, vtNotableDistance(ref))
		if pre := e.vpValueCheck(id).Distance.Preliminary; pre != nil {
			t.Fatalf("trust, notable: preliminary %+v", pre)
		}
		e.apply(id, TotalsOptions{Bulk: true})
		if row := e.rows(id)[valuecheck.MetricDistance]; row.Verdict != valuecheck.VerdictNotable || row.ReviewState != "" {
			t.Fatalf("trust, notable: run stored %s review %q", row.Verdict, row.ReviewState)
		}
		// strict, notable: the run sets a device-rule decision.
		strict := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(strict, valuecheck.MetricDistance, valuecheck.PolicyStrict)
		id = e.vpLegacy(vtAct{deviceID: strict}, vtNotableDistance(ref))
		pre = e.vpValueCheck(id).Distance.Preliminary
		if pre == nil || pre.Verdict != valuecheck.VerdictNotable {
			t.Fatalf("strict, notable: preliminary %+v", pre)
		}
		e.vpMatchesRun(id, valuecheck.MetricDistance, pre)
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" {
			t.Fatalf("strict run decided %s", vtDecision(d))
		}
	})
}
