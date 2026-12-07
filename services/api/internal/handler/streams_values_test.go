package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Tests of the values query parameter of the streams API, on the
// synthetic hike of recompute_value_totals_test.go.

func (e *rvtEnv) streamsReq(userID, id, query string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Get("/api/v1/activities/{id}", e.h.GetActivity)
	r.Get("/api/v1/activities/{id}/streams", e.h.GetStreams)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/streams"+query, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func decodeStreams(t *testing.T, rec *httptest.ResponseRecorder) []model.StreamResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("streams: %d %s", rec.Code, rec.Body.String())
	}
	var out []model.StreamResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode streams: %v", err)
	}
	return out
}

func lastDistance(t *testing.T, s []model.StreamResponse) float64 {
	t.Helper()
	for i := len(s) - 1; i >= 0; i-- {
		if s[i].DistanceM != nil {
			return *s[i].DistanceM
		}
	}
	t.Fatalf("no distance in %d rows", len(s))
	return 0
}

func TestStreamsAPI_EffectiveValues(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))
	if r, _ := e.row(id, "distance"); rvtStr(r.Source) != "gps" {
		t.Fatalf("distance source %s, want gps", rvtStr(r.Source))
	}
	c := e.cols(id)
	if c.DistanceM == nil {
		t.Fatal("activity without distance")
	}

	for _, q := range []string{"", "?values=effective"} {
		rec := e.streamsReq(e.userID, id, q)
		got := decodeStreams(t, rec)
		if h := rec.Header().Get("X-Derived-Fields"); h != "distance_m,speed_ms,grade_pct,gap_speed_ms" {
			t.Fatalf("query %q: X-Derived-Fields %q", q, h)
		}
		if d := lastDistance(t, got); !rvtNear(&d, *c.DistanceM, 0.01) {
			t.Fatalf("query %q: last distance %v, want %v", q, d, *c.DistanceM)
		}
	}

	rec := e.streamsReq(e.userID, id, "?values=stored")
	stored := decodeStreams(t, rec)
	if h := rec.Header().Get("X-Derived-Fields"); h != "" {
		t.Fatalf("stored: X-Derived-Fields %q, want none", h)
	}
	if d := lastDistance(t, stored); d == *c.DistanceM {
		t.Fatalf("stored last distance %v equals the effective total", d)
	}

	vc := e.detailValueCheck(id)
	if len(vc.DerivedFields) != 4 || vc.DerivedFields[0] != "distance_m" || vc.DerivedFields[3] != "gap_speed_ms" {
		t.Fatalf("value_check.derived_fields = %v", vc.DerivedFields)
	}
}

func TestStreamsAPI_FileActivityModesAgree(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))

	eff := e.streamsReq(e.userID, id, "")
	raw := e.streamsReq(e.userID, id, "?values=stored")
	if eff.Code != http.StatusOK || raw.Code != http.StatusOK {
		t.Fatalf("status %d / %d", eff.Code, raw.Code)
	}
	if !bytes.Equal(eff.Body.Bytes(), raw.Body.Bytes()) {
		t.Fatal("effective and stored bodies differ for a file-only activity")
	}
	if h := eff.Header().Get("X-Derived-Fields"); h != "" {
		t.Fatalf("X-Derived-Fields %q, want none", h)
	}
	vc := e.detailValueCheck(id)
	if vc.DerivedFields == nil || len(vc.DerivedFields) != 0 {
		t.Fatalf("derived_fields = %#v, want empty non-nil", vc.DerivedFields)
	}
}

func TestStreamsAPI_InvalidValuesAndForeign(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))

	rec := e.streamsReq(e.userID, id, "?values=bogus")
	if rec.Code != http.StatusBadRequest || problemCode(t, rec) != "invalid_values" {
		t.Fatalf("bogus: %d %s", rec.Code, rec.Body.String())
	}
	other := insertTestUser(t, e.pool)
	for _, q := range []string{"", "?values=stored"} {
		if rec := e.streamsReq(other, id, q); rec.Code != http.StatusNotFound {
			t.Fatalf("foreign %q: %d, want 404", q, rec.Code)
		}
	}
}
