package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Guards of pending value transitions: edits that would break a pending
// split, a split against a pending switch-back, the version that protects a
// queued transition, and dismissing a failed one.

// vgPost sends a POST with a JSON body to a route of h as the env's user.
func (e *rvtEnv) vgPost(pattern, path string, fn http.HandlerFunc, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Post(pattern, fn)
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// vgVersion is the metric's version in the status read.
func (e *rvtEnv) vgVersion(id string, m valuecheck.Metric) int {
	e.t.Helper()
	return e.vcrStatus(id).Metrics[m].Version
}

func vgIfMatch(v int) string { return `"` + strconv.Itoa(v) + `"` }

// While a split in one step is pending, a trim, applying the editor's edits
// and a fusion merge with the activity as a source are refused with 409
// split_in_progress; the split stays as requested.
func TestSplitPending_RefusesWindowAndStreamEdits(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	at := rvtStart.Add(splitAtOffset)
	acc := e.stsAccepted(e.stsPostSplit(id, at, true))
	before, _ := e.vtrState(id, valuecheck.MetricElevation)

	trim := e.vgPost("/api/v1/activities/{id}/trim", "/api/v1/activities/"+id+"/trim", e.h.TrimActivity,
		map[string]string{"trim_start": rvtStart.Add(time.Minute).Format(time.RFC3339)})
	e.stsInProgress("trim", trim, at, acc.NewActivityID)

	apply := e.vgPost("/api/v1/activities/{id}/edits/apply", "/api/v1/activities/"+id+"/edits/apply", e.h.ApplyActivityEdits, nil)
	e.stsInProgress("apply edits", apply, at, acc.NewActivityID)

	other := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'hiking', $3)`,
		other, e.userID, rvtStart)
	fuse := e.vgPost("/api/v1/fusion-merge", "/api/v1/fusion-merge", e.h.FusionMerge, map[string]any{
		"group_id": mergeTestGroup(t, e.h.DB, e.userID, []string{id, other}), "sources": []string{id, other}, "field_map": map[string]string{"hr": other},
	})
	e.stsInProgress("fusion merge", fuse, at, acc.NewActivityID)
	if n := e.vtrCount(`SELECT count(*) FROM activity_fusion_memberships WHERE source_id = ANY($1::uuid[])`, []string{id, other}); n != 0 {
		t.Fatalf("%d fusion memberships after the refused merge, want 0", n)
	}
	e.stsSplitKept(id, acc.NewActivityID, at, before.RequestedAt)
}

// A split in one step while a switch-back from the elevation model is
// pending is refused with 409 value_transition_pending: it would apply the
// model to part 1 against the user's latest request. The switch-back stays.
func TestSplit_RefusedWhileSwitchBackPending(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	if rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"}); rec.Code != http.StatusAccepted {
		t.Fatalf("PUT elevation file: %d %s, want 202", rec.Code, rec.Body.String())
	}
	for _, reapply := range []bool{true, false} {
		rec := e.stsPostSplit(id, rvtStart.Add(splitAtOffset), reapply)
		if rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeTransitionPending {
			t.Fatalf("split (reapply %t) during the switch-back: %d %s, want 409 %s", reapply, rec.Code, rec.Body.String(), valueCodeTransitionPending)
		}
	}
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.Target != valuecheck.SourceFile || st.Split != nil || st.State != database.ValueTransitionPending {
		t.Fatalf("transition %+v (exists %t), want the pending switch-back to file", st, ok)
	}
	if n := e.stsSplitRows(id); n != 0 {
		t.Fatalf("%d split rows, want none", n)
	}
}

// Queuing a transition bumps the metric's version: a second request with
// the version read before gets 409 and changes nothing. A request answered
// at once that cancels the pending transition bumps it as well, even when
// the decision row stays the same.
func TestValueTransition_QueueAndCancelBumpVersion(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.stsDEMActivity()
	v0 := e.vgVersion(id, valuecheck.MetricElevation)
	if v0 < 1 {
		t.Fatalf("elevation version %d, want a decision row", v0)
	}
	if rec := e.putDecision(id, valuecheck.MetricElevation, vgIfMatch(v0), map[string]string{"source": "file"}); rec.Code != http.StatusAccepted {
		t.Fatalf("PUT elevation file: %d %s, want 202", rec.Code, rec.Body.String())
	}
	v1 := e.vgVersion(id, valuecheck.MetricElevation)
	if v1 <= v0 {
		t.Fatalf("version %d after queuing, want > %d", v1, v0)
	}
	queued, _ := e.vtrState(id, valuecheck.MetricElevation)

	// A client that read v0 cannot replace or cancel the queued switch-back.
	for _, src := range []string{"recording", "dem"} {
		rec := e.putDecision(id, valuecheck.MetricElevation, vgIfMatch(v0), map[string]string{"source": src})
		if rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeVersionConflict {
			t.Fatalf("stale PUT %s: %d %s, want 409 %s", src, rec.Code, rec.Body.String(), valueCodeVersionConflict)
		}
	}
	if st, ok := e.vtrState(id, valuecheck.MetricElevation); !ok || st.Target != valuecheck.SourceFile || !st.RequestedAt.Equal(queued.RequestedAt) {
		t.Fatalf("transition %+v after the stale requests, want the queued switch-back", st)
	}

	// dem is in effect: the request is fulfilled at once and cancels the
	// switch-back; the decision row keeps its content, the version moves.
	rec := e.putDecision(id, valuecheck.MetricElevation, vgIfMatch(v1), map[string]string{"source": "dem"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT elevation dem: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		t.Fatal("switch-back still queued after the dem request")
	}
	if v2 := e.vgVersion(id, valuecheck.MetricElevation); v2 <= v1 || rec.Header().Get("ETag") != vgIfMatch(v2) {
		t.Fatalf("version %d (ETag %s) after the cancel, want > %d", v2, rec.Header().Get("ETag"), v1)
	}
}

// An activity without decision rows gets its check stored when a request
// is queued, so the version guards the transition from the start.
func TestValueTransition_QueueStoresTheFirstCheck(t *testing.T) {
	e := newSTSEnv(t)
	id, _ := e.vsbActivity(vsbFIT(t, vsbFITOptions{}), "fit")
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
	if v := e.vgVersion(id, valuecheck.MetricDistance); v != 0 {
		t.Fatalf("distance version %d without rows, want 0", v)
	}
	if rec := e.postCorrection(id, "correct-distance"); rec.Code != http.StatusAccepted {
		t.Fatalf("correct-distance: %d %s, want 202", rec.Code, rec.Body.String())
	}
	if _, ok := e.vtrState(id, valuecheck.MetricDistance); !ok {
		t.Fatal("no distance transition queued")
	}
	if n := e.vtrCount(`SELECT count(*) FROM activity_value_decisions WHERE activity_id = $1`, id); n != 3 {
		t.Fatalf("%d decision rows after the queued request, want 3", n)
	}
	if v := e.vgVersion(id, valuecheck.MetricDistance); v < 1 {
		t.Fatalf("distance version %d after the queued request, want >= 1", v)
	}
	rec := e.putDecision(id, valuecheck.MetricDistance, `"0"`, map[string]string{"source": "file"})
	if rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeVersionConflict {
		t.Fatalf("stale PUT distance file: %d %s, want 409", rec.Code, rec.Body.String())
	}
}
