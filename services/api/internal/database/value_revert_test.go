package database

import (
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Taking back an automatic correction restores the file value and leaves
// the finding open as a hint; no new automatic correction is made for it
// until the file, a decision of the user or a device rule changes it.
func TestApplyActivityTotals_RevertAuto(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	e.setSwitch(true)
	revert := &UserDecision{Metric: valuecheck.MetricDistance, Revert: true}

	reverted := func(t *testing.T) string {
		t.Helper()
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("fixture: %s, want auto/gps", vtDecision(d))
		}
		e.apply(id, TotalsOptions{UserDecision: revert})
		return id
	}
	wantHint := func(t *testing.T, id, when string) {
		t.Helper()
		d := e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.Verdict != valuecheck.VerdictImpossible || d.ReviewState != valueReviewOpen ||
			d.ReasonParams[valueParamAutoReverted] != 1 {
			t.Fatalf("%s: %s %s %q %v, want an open hint without a decision, marked reverted", when, vtDecision(d), d.Verdict, d.ReviewState, d.ReasonParams)
		}
		if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS*0.5) || c.DistanceSource != "device" {
			t.Fatalf("%s: column %v %q, want the file value", when, c.DistanceM, c.DistanceSource)
		}
	}

	t.Run("revert restores the file value and leaves the hint open", func(t *testing.T) {
		id := reverted(t)
		wantHint(t, id, "after revert")
		e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, id)
		e.apply(id, TotalsOptions{})
		wantHint(t, id, "after re-check with the switch on")
	})

	t.Run("an acknowledged revert stays acknowledged", func(t *testing.T) {
		id := reverted(t)
		if err := e.db.AcknowledgeActivityValueDecision(e.ctx, id, valuecheck.MetricDistance, nil); err != nil {
			t.Fatalf("acknowledge: %v", err)
		}
		e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, id)
		e.apply(id, TotalsOptions{})
		if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil || d.ReviewState != valueReviewAcknowledged {
			t.Fatalf("after re-check: %s %q, want acknowledged without a decision", vtDecision(d), d.ReviewState)
		}
	})

	t.Run("the user's decision drops the marker", func(t *testing.T) {
		id := reverted(t)
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "user/gps" || d.ReasonParams[valueParamAutoReverted] != 0 {
			t.Fatalf("after apply: %s %v", vtDecision(d), d.ReasonParams)
		}
		// Clearing the user's decision lets the policy decide again.
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Clear: true}})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("after clear: %s, want auto/gps", vtDecision(d))
		}
	})

	t.Run("a new file drops the marker", func(t *testing.T) {
		id := reverted(t)
		f := vtImpossibleDistance(ref)
		f.DistanceM = new(ref.GPS * 0.4)
		e.apply(id, TotalsOptions{File: f})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" || d.ReasonParams[valueParamAutoReverted] != 0 {
			t.Fatalf("after new file: %s %v, want auto/gps without the marker", vtDecision(d), d.ReasonParams)
		}
	})

	t.Run("nothing to revert", func(t *testing.T) {
		plain := e.activity(vtAct{})
		e.apply(plain, TotalsOptions{File: vtPlausible(ref)})
		user := e.activity(vtAct{})
		e.apply(user, TotalsOptions{File: vtImpossibleDistance(ref),
			UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceFile}})
		for name, id := range map[string]string{"no decision": plain, "user decision": user} {
			if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{UserDecision: revert}); !errors.Is(err, ErrValueNothingToRevert) {
				t.Fatalf("%s: %v, want ErrValueNothingToRevert", name, err)
			}
		}
	})
}

// The revert request takes back only an automatic decision. The user's own
// decision (a carried-over legacy correction included), a device rule's
// decision and an automatic decision whose file value is not known get
// ErrValueNothingToRevert; nothing changes, nothing is queued, and the
// revert never becomes the user's file decision.
func TestRequestValueDecision_RevertOnlyAuto(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	e.setSwitch(true)
	cases := []struct {
		name, update string
	}{
		{"carried-over legacy correction", `UPDATE activity_value_decisions
			SET origin = 'user', reason_code = 'migrated', reason_params = '{"migrated": 1}',
			    file_value = NULL, file_origin = NULL, review_state = 'acknowledged', acknowledged_at = now()
			WHERE activity_id = $1 AND metric = 'distance'`},
		{"device rule decision with an unknown file value", `UPDATE activity_value_decisions
			SET origin = 'device_rule', file_value = NULL, file_origin = NULL
			WHERE activity_id = $1 AND metric = 'distance'`},
		{"automatic decision with an unknown file value", `UPDATE activity_value_decisions
			SET file_value = NULL, file_origin = NULL
			WHERE activity_id = $1 AND metric = 'distance'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := e.activity(vtAct{})
			e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
			e.exec(tc.update, id)
			before := e.rows(id)[valuecheck.MetricDistance]
			_, err := e.db.RequestActivityValueDecision(e.ctx, id, e.user,
				UserDecision{Metric: valuecheck.MetricDistance, Revert: true}, ValueRequestOptions{OriginalReadable: true})
			if !errors.Is(err, ErrValueNothingToRevert) {
				t.Fatalf("revert: %v, want ErrValueNothingToRevert", err)
			}
			after := e.rows(id)[valuecheck.MetricDistance]
			if vtDecision(after) != vtDecision(before) || after.ReviewState != before.ReviewState ||
				after.FileOrigin != before.FileOrigin || after.Version != before.Version {
				t.Fatalf("after revert: %s %q %q v%d, want unchanged %s %q %q v%d", vtDecision(after), after.ReviewState, after.FileOrigin, after.Version,
					vtDecision(before), before.ReviewState, before.FileOrigin, before.Version)
			}
			var queued int
			if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_value_transitions WHERE activity_id = $1`, id).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if queued != 0 {
				t.Fatalf("%d transitions queued, want none", queued)
			}
		})
	}
}
