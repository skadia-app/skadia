package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Dismissing a failed value transition (DELETE …/value-decisions/{metric}/transition).

// DELETE …/transition removes only a failed transition: pending is 409,
// a stale If-Match is 409, the current one removes it and bumps the version
// while the decision, the effective source and the stored altitude stay.
// Nothing to dismiss is 200.
func TestDismissFailedValueTransition(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	dismiss := func(ifMatch string) *httptest.ResponseRecorder {
		return e.valueReq(e.userID, http.MethodDelete, "/api/v1/activities/"+id+"/value-decisions/elevation/transition", ifMatch, nil)
	}
	if rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"}); rec.Code != http.StatusAccepted {
		t.Fatalf("PUT elevation file: %d %s, want 202", rec.Code, rec.Body.String())
	}
	if rec := dismiss(""); rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeTransitionPending {
		t.Fatalf("dismiss pending: %d %s, want 409 %s", rec.Code, rec.Body.String(), valueCodeTransitionPending)
	}
	e.exec(`UPDATE activity_value_transitions SET failed_code = 'parse_failed' WHERE activity_id = $1 AND metric = 'elevation'`, id)
	before := e.vcrValueCheck(id).Elevation
	if before.Transition == nil || before.Transition.State != database.ValueTransitionFailed {
		t.Fatalf("transition %+v, want failed", before.Transition)
	}
	if rec := dismiss(vgIfMatch(before.Version - 1)); rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeVersionConflict {
		t.Fatalf("dismiss stale: %d %s, want 409", rec.Code, rec.Body.String())
	}
	rec := dismiss(vgIfMatch(before.Version))
	var after database.ActivityValueCheck
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &after) != nil {
		t.Fatalf("dismiss failed: %d %s, want 200", rec.Code, rec.Body.String())
	}
	el := after.Elevation
	if el.Transition != nil || el.Version <= before.Version || rec.Header().Get("ETag") != vgIfMatch(el.Version) ||
		el.EffectiveSource != before.EffectiveSource || el.Decision == nil || before.Decision == nil || *el.Decision != *before.Decision {
		t.Fatalf("after dismiss: transition %+v version %d source %s decision %+v; before version %d source %s decision %+v",
			el.Transition, el.Version, el.EffectiveSource, el.Decision, before.Version, before.EffectiveSource, before.Decision)
	}
	if alt := e.firstPositionedAltitude(id); alt != vsbDEM {
		t.Fatalf("stored altitude %.2f after dismiss, want the model's %.2f", alt, vsbDEM)
	}
	if rec := dismiss(""); rec.Code != http.StatusOK {
		t.Fatalf("dismiss again: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := e.valueReq(e.userID, http.MethodDelete, "/api/v1/activities/not-an-id/value-decisions/elevation/transition", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("dismiss malformed id: %d, want 404", rec.Code)
	}
}

// A split in one step that is pending is not dismissed.
func TestDismissFailedValueTransition_PendingSplit(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))
	rec := e.valueReq(e.userID, http.MethodDelete, "/api/v1/activities/"+id+"/value-decisions/elevation/transition", "", nil)
	e.stsInProgress("dismiss", rec, at, acc.NewActivityID)
}
