package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// An activity without decision rows (imported before the check existed)
// shows the preliminary assessment in GET …/value-check, and the user can
// take the suggestion with PUT …/value-decisions/{metric} (If-Match 0).
func TestValueDecisionAPI_PreliminaryWithoutRow(t *testing.T) {
	e, _ := newVCEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)
	id, _ := e.activity(rvtFIT(t, fileDist))
	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)

	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}/value-check", e.h.GetActivityValueCheck)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/value-check", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET value-check: %d %s", rec.Code, rec.Body.String())
	}
	var raw struct {
		ValueCheck map[string]json.RawMessage `json:"value_check"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var pre struct {
		Verdict    string `json:"verdict"`
		ReasonCode string `json:"reason_code"`
		Suggested  *struct {
			Source string `json:"source"`
		} `json:"suggested"`
	}
	metric := func(name string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw.ValueCheck[name], &m); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		return m
	}
	dist := metric("distance")
	if err := json.Unmarshal(dist["preliminary"], &pre); err != nil {
		t.Fatalf("decode preliminary %s: %v", dist["preliminary"], err)
	}
	if pre.Verdict != string(valuecheck.VerdictImpossible) || pre.ReasonCode == "" || pre.Suggested == nil || pre.Suggested.Source != "gps" {
		t.Fatalf("distance preliminary %s", dist["preliminary"])
	}
	if string(dist["verdict"]) != "null" || string(dist["version"]) != "0" {
		t.Fatalf("stored fields without a row: verdict %s version %s", dist["verdict"], dist["version"])
	}
	for _, m := range []string{"elevation", "moving_time"} {
		if p, ok := metric(m)["preliminary"]; !ok || string(p) != "null" {
			t.Fatalf("%s preliminary %s (present %v), want null", m, p, ok)
		}
	}

	// Taking the suggestion works without a row.
	rec = e.putDecision(id, valuecheck.MetricDistance, quoted(0), map[string]string{"source": "gps"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT gps without a row: %d %s", rec.Code, rec.Body.String())
	}
	d := decodeValueCheck(t, rec).Distance
	if d.EffectiveSource != valuecheck.SourceGPS || d.Decision == nil || d.Decision.Origin != valuecheck.OriginUser ||
		d.Version != 1 || d.Preliminary != nil || rvtStr(d.ReviewState) != "acknowledged" {
		t.Fatalf("after PUT gps: %+v", d)
	}
	if !rvtNear(d.FileValue, fileDist, 0.01) {
		t.Fatalf("file value %s, want %v kept", rvtF(d.FileValue), fileDist)
	}
}
