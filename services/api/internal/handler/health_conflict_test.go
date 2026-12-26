package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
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

func TestManualHealthMobileCalendar(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)
	ctx := t.Context()
	t.Cleanup(func() {
		for _, table := range []string{"health_sleep", "health_snapshots", "health_weight_entries", "health_blood_pressure"} {
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id=$1", uid); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err := pool.Exec(ctx, "UPDATE users SET timezone='Etc/GMT+5' WHERE id=$1", uid); err != nil {
		t.Fatal(err)
	}
	post := func(kind, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"date":"2025-01-02","type":"`+kind+`","data":`+body+`}`))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ingestHealthDataInner(rr, req, uid)
		if rr.Code != want {
			t.Fatalf("%s: %d %s", kind, rr.Code, rr.Body)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type)
	    VALUES ($1,'2025-01-02T00:00:00Z',42,'mobile')`, uid); err != nil {
		t.Fatal(err)
	}
	post("hrv", `{"rmssd_ms":48}`, 200)
	readings, err := h.DB.GetHealthHRV(ctx, uid, "2025-01-02", "2025-01-02")
	if err != nil || len(readings) != 1 || readings[0].RmssdMS == nil || *readings[0].RmssdMS != 48 || readings[0].MeasuredAtUTC.UTC().Hour() != 0 || readings[0].CalendarDate != "2025-01-02" {
		t.Fatalf("HRV day %+v %v", readings, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE users SET timezone='Pacific/Kiritimati' WHERE id=$1", uid); err != nil {
		t.Fatal(err)
	}
	for _, reading := range []string{`"type":"weight","data":{"weight_g":69000}`, `"type":"blood_pressure","data":{"systolic":120,"diastolic":80}`} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"date":"2025-01-04T12:00:00Z",`+reading+"}"))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.ingestHealthDataInner(rr, req, uid)
		if rr.Code != 200 {
			t.Fatal(rr.Body)
		}
	}
	weights, err := h.DB.GetHealthWeight(ctx, uid, "2025-01-05", "2025-01-05")
	if err != nil || len(weights) != 1 {
		t.Errorf("timestamped weight: %+v %v", weights, err)
	}
	pressures, err := h.DB.GetHealthBloodPressure(ctx, uid, "2025-01-05", "2025-01-05")
	if err != nil || len(pressures) != 1 {
		t.Errorf("timestamped pressure: %+v %v", pressures, err)
	}
	post("sleep", `{"deep_seconds":1000}`, 200)
	latestNight := func() (*model.HealthSleep, error) {
		overview, err := h.DB.GetHealthOverview(ctx, uid)
		if err != nil {
			return nil, err
		}
		return overview.LatestSleep, nil
	}
	night, err := latestNight()
	midnight := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	if err != nil || night == nil || !night.SleepStartUTC.Equal(midnight) || !night.SleepEndUTC.Equal(midnight) || *night.DeepSeconds != 1000 {
		t.Fatalf("stage-only night %+v %v", night, err)
	}
	post("sleep", `{"sleep_start_utc":"bad"}`, 400)
	post("sleep", `{"sleep_start_utc":"2025-01-02T03:00:00Z","sleep_end_utc":"2025-01-02T11:00:00Z"}`, 200)
	post("sleep", `{"sleep_start_utc":"2025-01-02T12:00:00Z"}`, 200) // half a window changes nothing
	post("sleep", `{"deep_seconds":3600}`, 200)
	night, err = latestNight()
	if err != nil || night == nil || night.DeepSeconds == nil || *night.DeepSeconds != 3600 || night.SleepEndUTC.UTC().Hour() != 11 {
		t.Fatalf("night %+v %v", night, err)
	}
	post("weight", `{"weight_g":71000}`, 200)
	post("blood_pressure", `{"systolic":120,"diastolic":80}`, 200)
	for _, table := range []string{"health_weight_entries", "health_blood_pressure"} {
		var day string
		if err := pool.QueryRow(ctx, "SELECT (measured_at_utc AT TIME ZONE 'UTC')::date::text FROM "+table+" WHERE user_id=$1 ORDER BY measured_at_utc LIMIT 1", uid).Scan(&day); err != nil || day != "2025-01-02" {
			t.Fatalf("%s %s %v", table, day, err)
		}
	}
}

func TestMobileHealthKeepsBetterSources(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)
	ctx := t.Context()
	for _, tc := range []struct {
		kind, date, table, columns, values, same, different, field, extra string
	}{
		{"weight", "2025-01-01T12:00:00Z", "health_weight_entries", "measured_at_utc,weight_g", "'2025-01-01T12:00:00Z',70000",
			`{"weight_g":70000}`, `{"weight_g":71000}`, "weight_g", `{"weight_g":70000,"bmi":22.1}`},
		{"blood_pressure", "2025-01-01T12:00:00Z", "health_blood_pressure", "measured_at_utc,systolic,diastolic", "'2025-01-01T12:00:00Z',120,80",
			`{"systolic":120,"diastolic":80}`, `{"systolic":122,"diastolic":80}`, "systolic", `{"systolic":120,"diastolic":80,"pulse":61}`},
		{"hrv", "2025-01-01", "health_snapshots", "measured_at_utc,rmssd_ms,time_of_day", "'2025-01-01T00:00:00Z',54,'night'",
			`{"rmssd_ms":54}`, `{"rmssd_ms":49}`, "rmssd_ms", `{"sdrr_ms":60.5}`},
		{"sleep", "2025-01-01", "health_sleep", "calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds", "'2025-01-01','2024-12-31T23:00:00Z','2025-01-01T08:00:00Z',3600",
			`{"deep_seconds":3600}`, `{"deep_seconds":2500}`, "deep_seconds", `{"rem_seconds":4000}`},
		{"resting_hr", "2025-01-01", "health_daily_summary", "calendar_date,resting_heart_rate", "'2025-01-01',54",
			`{"resting_hr_bpm":54}`, `{"resting_hr_bpm":56}`, "resting_heart_rate", `{"resting_hr_bpm":54}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Cleanup(func() {
				if _, err := pool.Exec(context.Background(), "DELETE FROM "+tc.table+" WHERE user_id=$1", uid); err != nil {
					t.Error(err)
				}
			})
			if _, err := pool.Exec(ctx, "INSERT INTO "+tc.table+" (user_id,source_type,"+tc.columns+") VALUES ($1,'garmin_fit',"+tc.values+")", uid); err != nil {
				t.Fatal(err)
			}
			post := func(data string, notStored ...string) {
				t.Helper()
				body, err := json.Marshal(healthIngestRequest{Type: tc.kind, Date: tc.date, Data: json.RawMessage(data)})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
				req.Header.Set("Content-Type", "application/json")
				rr := httptest.NewRecorder()
				h.ingestHealthDataInner(rr, req, uid)
				var got healthIngestResponse
				if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != 200 || got.Status != "ok" || !slices.Equal(got.NotStored, notStored) {
					t.Fatalf("want not_stored %v: %d %s %v", notStored, rr.Code, rr.Body, err)
				}
			}
			post(tc.same)
			post(tc.different, tc.field)
			post(tc.extra)
			post(tc.extra)
			if tc.kind == "sleep" {
				post(`{"sleep_start_utc":"2024-12-31T22:00:00Z","light_seconds":9000}`, "sleep_start_utc")
				post(`{"sleep_end_utc":"2025-01-01T07:00:00Z"}`, "sleep_end_utc")
			}
		})
	}
}

func TestIngestHealthDataTimes(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)
	later := time.Now().UTC().AddDate(0, 0, 2).Format(time.RFC3339)
	for _, tc := range []struct {
		name, kind, date, data, table string
		code                          int
		notStored                     []string
		rows                          int
	}{
		{"weight in a mistyped year", "weight", "0026-01-02T07:00:00Z", `{"weight_g":70000,"bmi":22.5}`, "health_weight_entries", 200, []string{"bmi", "weight_g"}, 0},
		{"weight in the future", "weight", later, `{"weight_g":70000}`, "health_weight_entries", 200, []string{"weight_g"}, 0},
		{"weight on a future day", "weight", "2999-01-02", `{"weight_g":70000}`, "health_weight_entries", 200, []string{"weight_g"}, 0},
		{"blood pressure", "blood_pressure", later, `{"systolic":120,"diastolic":80,"pulse":55}`, "health_blood_pressure", 200, []string{"diastolic", "pulse", "systolic"}, 0},
		{"variability", "hrv", "2999-01-02", `{"rmssd_ms":40,"time_of_day":"night"}`, "health_snapshots", 200, []string{"rmssd_ms"}, 0},
		{"resting heart rate", "resting_hr", "0026-01-02", `{"resting_hr_bpm":50}`, "health_daily_summary", 200, []string{"resting_heart_rate"}, 0},
		{"sleep on a future day", "sleep", "2999-01-02", `{"deep_seconds":3600}`, "health_sleep", 200, []string{"deep_seconds"}, 0},
		{"sleep with a future end", "sleep", "2025-01-02", `{"sleep_start_utc":"2025-01-01T22:00:00Z","sleep_end_utc":"2999-01-02T06:00:00Z"}`, "health_sleep", 200, []string{"sleep_end_utc", "sleep_start_utc"}, 0},
		{"no date", "resting_hr", "2025-13-40", `{"resting_hr_bpm":50}`, "health_daily_summary", 400, nil, 0},
		{"invalid value", "weight", "2999-01-02", `{"weight_g":0}`, "health_weight_entries", 400, nil, 0},
		{"clock slightly ahead", "weight", time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339), `{"weight_g":70000}`, "health_weight_entries", 200, nil, 1},
		{"present day furthest east", "resting_hr", time.Now().UTC().Add(14*time.Hour - time.Minute).Format(time.DateOnly), `{"resting_hr_bpm":50}`, "health_daily_summary", 200, nil, 1},
		{"resting heart rate without a zone", "resting_hr", "2025-01-02T23:30:00", `{"resting_hr_bpm":49}`, "(SELECT * FROM health_daily_summary WHERE calendar_date = '2025-01-02') AS d", 200, nil, 1},
		{"resting heart rate with a time", "resting_hr", "2025-01-02T23:30:00-05:00", `{"resting_hr_bpm":50}`, "(SELECT * FROM health_daily_summary WHERE calendar_date = '2025-01-02') AS d", 200, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(healthIngestRequest{Type: tc.kind, Date: tc.date, Data: json.RawMessage(tc.data)})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			h.ingestHealthDataInner(rr, req, uid)
			var got struct {
				NotStored []string `json:"not_stored"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != tc.code || !slices.Equal(got.NotStored, tc.notStored) {
				t.Fatalf("want %d with not_stored %v: %d %s %v", tc.code, tc.notStored, rr.Code, rr.Body, err)
			}
			var rows int
			if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM "+tc.table+" WHERE user_id=$1", uid).Scan(&rows); err != nil || rows != tc.rows {
				t.Fatalf("stored rows: %d, want %d %v", rows, tc.rows, err)
			}
		})
	}
}

func TestCreateHealthRestingHeartRate(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM health_daily_summary WHERE user_id=$1", uid); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(t.Context(), `UPDATE users SET timezone='Pacific/Auckland' WHERE id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.UpsertHealthDailySummary(t.Context(), &model.HealthDailySummary{UserID: uid, CalendarDate: "2025-01-02", RestingHeartRate: new(48), TotalSteps: new(9000), SourceType: "garmin"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		code       int
		want       map[string]any
	}{
		{"no value", `{}`, 400, nil},
		{"too high", `{"resting_heart_rate":251}`, 400, nil},
		{"invalid time", `{"measured_at":"yesterday","resting_heart_rate":50}`, 400, nil},
		{"mistyped year", `{"measured_at":"0026-01-02T07:00:00Z","resting_heart_rate":50}`, 400, nil},
		{"future time", `{"measured_at":"2999-01-02T07:00:00Z","resting_heart_rate":50}`, 400, nil},
		// 20:00 UTC is already the next day in the account zone.
		{"protected value", `{"measured_at":"2025-01-01T20:00:00Z","resting_heart_rate":52}`, 409, nil},
		{"confirmed", `{"measured_at":"2025-01-01T20:00:00Z","resting_heart_rate":52,"override":true}`, 201,
			map[string]any{"calendar_date": "2025-01-02", "resting_heart_rate": 52.0, "total_steps": 9000.0}},
		{"free day", `{"measured_at":"2025-01-03T20:00:00Z","resting_heart_rate":50}`, 201,
			map[string]any{"calendar_date": "2025-01-04", "resting_heart_rate": 50.0, "source_type": "manual"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			h.createHealthRestingHeartRateInner(rr, req, uid)
			if rr.Code != tc.code {
				t.Fatalf("status = %d %s, want %d", rr.Code, rr.Body, tc.code)
			}
			var row map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			for key, want := range tc.want {
				if row[key] != want {
					t.Errorf("%s = %v, want %v", key, row[key], want)
				}
			}
		})
	}
}

// Without an end the lists contain the whole present day of the account, also a
// reading of this second or from a clock that is slightly ahead.
func TestHealthListsIncludeTheWholePresentDay(t *testing.T) {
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
	// Midday of the account, so that the reading stays on the present day.
	zone := fmt.Sprintf("Etc/GMT%+d", time.Now().UTC().Hour()-12)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET timezone=$2 WHERE id=$1`, uid, zone); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(30 * time.Second)
	if err := h.DB.UpsertHealthWeightEntry(t.Context(), &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at, WeightG: 70100, SourceType: "manual"}); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.UpsertHealthBloodPressure(t.Context(), &model.HealthBloodPressure{UserID: uid, MeasuredAtUTC: at, Systolic: new(121), Diastolic: new(79), SourceType: "manual"}); err != nil {
		t.Fatal(err)
	}
	for name, get := range map[string]http.HandlerFunc{"weight": h.GetHealthWeight, "blood pressure": h.GetHealthBloodPressure} {
		req := httptest.NewRequest(http.MethodGet, "/?from="+at.AddDate(-1, 0, 0).Format(time.DateOnly), nil)
		rr := httptest.NewRecorder()
		get(rr, req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, uid)))
		var rows []map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil || len(rows) != 1 {
			t.Errorf("%s: %d %s, want one reading", name, rr.Code, rr.Body)
		}
	}
}
