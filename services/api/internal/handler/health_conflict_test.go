package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestManualHealthConflictAndOverride(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)
	t.Cleanup(func() {
		for _, table := range []string{"health_weight_entries", "health_blood_pressure"} {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id=$1", uid); err != nil {
				t.Error(err)
			}
		}
	})
	at := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := h.DB.UpsertHealthWeightEntry(t.Context(), &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at, BodyFatPct: new(19.0), WeightG: 70000, SourceType: "garmin_fit"}); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.UpsertHealthBloodPressure(t.Context(), &model.HealthBloodPressure{UserID: uid, MeasuredAtUTC: at, Systolic: new(120), Diastolic: new(80), Pulse: new(62), SourceType: "garmin"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		write        func(http.ResponseWriter, *http.Request, string)
		body, source string
	}{
		{h.createHealthWeightEntryInner, `{"measured_at_utc":"2025-01-01T12:00:00Z","weight_g":70000}`, "garmin_fit"},
		{h.createHealthBloodPressureInner, `{"measured_at":"2025-01-01T12:00:00Z","systolic":120,"diastolic":80}`, "garmin"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		tc.write(rr, req, uid)
		var row map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &row); err != nil || rr.Code != 201 || row["source_type"] != tc.source {
			t.Fatalf("equal value: %d %s %v", rr.Code, rr.Body, err)
		}
	}
	// The server sets the source of an entry; a submitted one is ignored.
	for _, body := range []string{`"weight_g":68000,"source_type":"garmin"`, `"weight_g":68500,"source_type":"manual_override"`} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"measured_at_utc":"2025-01-03T12:00:00Z",`+body+"}"))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.createHealthWeightEntryInner(rr, req, uid)
		if rr.Code != 201 || !strings.Contains(rr.Body.String(), `"source_type":"manual"`) {
			t.Errorf("submitted source: %d %s", rr.Code, rr.Body)
		}
	}
	for _, tc := range []struct {
		write               func(http.ResponseWriter, *http.Request, string)
		body, key, retained string
		value, old          float64
	}{
		{h.createHealthWeightEntryInner, `{"measured_at_utc":"2025-01-01T12:00:00Z","weight_g":71000`, "weight_g", "body_fat_pct", 71000, 19},
		{h.createHealthBloodPressureInner, `{"measured_at":"2025-01-01T12:00:00Z","systolic":125,"diastolic":82`, "systolic", "pulse", 125, 62},
	} {
		for _, override := range []bool{false, true} {
			body := tc.body
			if override {
				body += `,"override":true`
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body+"}"))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			tc.write(rr, req, uid)
			if !override {
				if rr.Code != 409 {
					t.Errorf("want conflict: %d %s", rr.Code, rr.Body)
				}
				continue
			}
			var row map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &row); err != nil || rr.Code != 201 || row[tc.key] != tc.value || row[tc.retained] != tc.old || row["source_type"] != "manual_override" {
				t.Fatalf("persisted response: %d %s %v", rr.Code, rr.Body, err)
			}
		}
	}
}
