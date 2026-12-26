package database

import (
	"cmp"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := range n {
			out = append(out, append(append(append([]int{}, p[:i]...), n-1), p[i:]...))
		}
	}
	return out
}

// Every order and repetition of the same observations must give the same
// values and the same recorded sources.
func TestMergeHealthMetricsOrder(t *testing.T) {
	pool := testdb.Open(t)
	merge := func(stored, incoming string) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(t.Context(), `SELECT merge_health_metrics($1::jsonb, $2::jsonb)::text`, stored, incoming).Scan(&out); err != nil {
			t.Fatalf("merge %s into %s: %v", incoming, stored, err)
		}
		return out
	}
	obs := func(source, values, meta string) string {
		return fmt.Sprintf(`{"source_type":%q,%s,"metric_meta":{%s}}`, source, values, meta)
	}
	rhr := func(source string, v int, meta string) string {
		return obs(source, fmt.Sprintf(`"resting_heart_rate":%d`, v), `"resting_heart_rate":{`+meta+`}`)
	}
	for _, tc := range []struct {
		name, stored string
		in           []string
		want         map[string]any // field → value, nil for empty
	}{
		{"daily reading and weekly mean", `{}`, []string{
			rhr("garmin", 52, `"export":"2026-05-02"`),
			rhr("garmin_fit", 58, `"at":100`), rhr("garmin_fit", 49, `"at":200`),
			obs("garmin", `"resting_heart_rate_7d_avg":54`, ``),
		}, map[string]any{"resting_heart_rate": 52.0, "resting_heart_rate_7d_avg": 54.0, "source_type": "garmin"}},
		{"provisional export value yields to the device", `{}`, []string{
			rhr("garmin", 52, `"export":"2026-05-01","provisional":true`), rhr("garmin_fit", 48, `"at":200`),
		}, map[string]any{"resting_heart_rate": 48.0, "source_type": "garmin_fit"}},
		{"next export replaces the provisional value", `{}`, []string{
			rhr("garmin", 52, `"export":"2026-05-01","provisional":true`), rhr("garmin_fit", 48, `"at":200`),
			rhr("garmin", 47, `"export":"2026-05-09"`),
		}, map[string]any{"resting_heart_rate": 47.0}},
		{"legacy value yields to a reading, not to the mean", `{"source_type":"garmin","resting_heart_rate":54,"total_steps":10}`, []string{
			obs("garmin", `"resting_heart_rate_7d_avg":54`, ``), rhr("garmin_fit", 51, `"at":5`),
		}, map[string]any{"resting_heart_rate": 51.0, "resting_heart_rate_7d_avg": 54.0, "total_steps": 10.0}},
		{"legacy value stays without a reading", `{"source_type":"garmin_fit","resting_heart_rate":54}`, []string{
			obs("garmin", `"resting_heart_rate_7d_avg":54`, ``),
		}, map[string]any{"resting_heart_rate": 54.0}},
		{"newer export lowers a value", `{}`, []string{
			obs("garmin", `"weight_g":70500`, `"weight_g":{"export":"2026-05-01"}`),
			obs("garmin", `"weight_g":70100`, `"weight_g":{"export":"2026-06-01"}`),
			obs("garmin_fit", `"weight_g":70900`, ``),
		}, map[string]any{"weight_g": 70100.0}},
		{"confirmed entry outlasts every import", `{}`, []string{
			obs("manual_override", `"weight_g":70000`, `"weight_g":{"at":1}`),
			obs("garmin", `"weight_g":71000`, `"weight_g":{"export":"2026-06-01"}`), obs("garmin_fit", `"weight_g":72000,"bmi":22.5`, ``),
		}, map[string]any{"weight_g": 70000.0, "bmi": 22.5, "source_type": "manual_override"}},
		{"later record of a day wins across files", `{}`, []string{
			obs("garmin", `"atl_acute":300`, `"atl_acute":{"at":10,"export":"2026-06-01"}`),
			obs("garmin", `"atl_acute":250`, `"atl_acute":{"at":20,"export":"2026-05-01"}`),
			obs("garmin", `"atl_acute":400`, `"atl_acute":{"at":15,"export":"2026-06-01"}`),
		}, map[string]any{"atl_acute": 250.0}},
		{"last position wins without a timestamp", `{}`, []string{
			obs("garmin", `"atl_acute":300`, `"atl_acute":{"pos":["A.json",9]}`),
			obs("garmin", `"atl_acute":250`, `"atl_acute":{"pos":["A.json",10]}`),
			obs("garmin", `"atl_acute":200`, `"atl_acute":{"pos":["B.json",1]}`),
		}, map[string]any{"atl_acute": 200.0}},
		{"oxygen value without confidence clears the old one", `{}`, []string{
			obs("garmin_fit", `"spo2_pct":88,"confidence":3`, ``), obs("garmin_fit", `"spo2_pct":96,"confidence":null`, ``),
		}, map[string]any{"spo2_pct": 96.0, "confidence": nil}},
		{"blood pressure is one reading", `{}`, []string{
			obs("garmin", `"systolic":120,"diastolic":80`, `"systolic":{"export":"2026-05-01"}`),
			obs("garmin", `"systolic":118,"diastolic":85`, `"systolic":{"export":"2026-06-01"}`),
			obs("mobile", `"pulse":61`, `"pulse":{"at":1}`),
		}, map[string]any{"systolic": 118.0, "diastolic": 85.0, "pulse": 61.0}},
		{"sleep end alone never changes a window", `{}`, []string{
			obs("garmin", `"sleep_start_utc":"2026-05-01T21:00:00+00:00","sleep_end_utc":"2026-05-02T05:00:00+00:00"`, ``),
			obs("garmin_fit", `"sleep_end_utc":"2026-05-02T06:00:00+00:00","score_overall":80`, ``),
			obs("mobile", `"sleep_start_utc":"2026-05-02T00:00:00+00:00","sleep_end_utc":"2026-05-02T00:00:00+00:00"`, `"sleep_start_utc":{"placeholder":true,"at":1}`),
		}, map[string]any{"sleep_start_utc": "2026-05-01T21:00:00+00:00", "sleep_end_utc": "2026-05-02T05:00:00+00:00", "score_overall": 80.0}},
		{"equal sources take the higher value", `{}`, []string{
			obs("garmin", `"score":61,"level":"LOW"`, ``), obs("garmin", `"score":59,"level":"MODERATE"`, ``),
		}, map[string]any{"score": 61.0, "level": "MODERATE"}},
		{"row facts survive", `{}`, []string{
			obs("garmin_fit", `"weight_g":70000`, `"fit_offset":7200`), obs("garmin", `"weight_g":70100`, `"key":"instant:x"`),
			obs("garmin_fit", `"weight_g":70000`, `"fit_offset":3600`),
		}, map[string]any{"weight_g": 70100.0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := ""
			for _, order := range permutations(len(tc.in)) {
				row := tc.stored
				for range 2 {
					for _, i := range order {
						row = merge(row, tc.in[i])
					}
				}
				if first == "" {
					first = row
				}
				if row != first {
					t.Fatalf("order %v:\n%s\nwant\n%s", order, row, first)
				}
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(first), &got); err != nil {
				t.Fatal(err)
			}
			for field, want := range tc.want {
				if got[field] != want {
					t.Errorf("%s = %v, want %v (%s)", field, got[field], want, first)
				}
			}
		})
	}
}

// Two imports of one day at the same time end like two in a row, whether the
// row exists or not.
func TestHealthConcurrentImports(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	for i := range 10 {
		day := time.Date(2026, 3, 1+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		if i%2 == 0 {
			if err := db.UpsertHealthDailySummary(t.Context(), &model.HealthDailySummary{UserID: uid, CalendarDate: day, TotalSteps: new(1), SourceType: "garmin_fit"}); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		for _, s := range []*model.HealthDailySummary{
			{SourceType: "garmin", TotalSteps: new(9000), RestingHeartRate: new(52), Origin: model.HealthOrigin{ExportState: "2026-06-01"}},
			{SourceType: "garmin", TotalSteps: new(9500), RestingHeartRate: new(55), Origin: model.HealthOrigin{ExportState: "2026-05-01"}},
			{SourceType: "garmin_fit", RestingHeartRate: new(48), MaxHeartRate: new(170), Origin: model.HealthOrigin{ObservedAt: time.UnixMicro(5)}},
		} {
			s.UserID, s.CalendarDate = uid, day
			wg.Go(func() {
				if err := db.UpsertHealthDailySummary(t.Context(), s); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		rows, err := db.GetHealthDailySummaries(t.Context(), uid, day, day)
		if err != nil || len(rows) != 1 || *rows[0].TotalSteps != 9000 || *rows[0].RestingHeartRate != 52 || *rows[0].MaxHeartRate != 170 {
			t.Errorf("%s: %+v %v", day, rows, err)
		}
	}
}

func TestHealthConfirmedEntry(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	at := time.Date(2026, 3, 1, 6, 0, 0, 0, time.UTC)
	write := func(source, state string, grams int) error {
		return db.UpsertHealthWeightEntry(t.Context(), &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at, WeightG: grams, SourceType: source, Origin: model.HealthOrigin{ExportState: state}})
	}
	for i, step := range []struct {
		source, state string
		grams, want   int
		err           error
	}{
		{"garmin", "2026-05-01", 70000, 70000, nil},
		{"manual", "", 70000, 70000, nil},
		{"manual", "", 71000, 70000, ErrHealthConflict},
		{"manual_override", "", 70000, 70000, nil}, // the same value, now confirmed
		{"garmin", "2026-06-01", 69000, 70000, nil},
		{"garmin", "2026-04-01", 72000, 70000, nil},
		{"garmin_fit", "", 73000, 70000, nil},
		{"manual_override", "", 68000, 68000, nil}, // the last confirmed entry
		{"manual", "", 67000, 68000, ErrHealthConflict},
	} {
		if err := write(step.source, step.state, step.grams); err != step.err {
			t.Fatalf("step %d: %v, want %v", i, err, step.err)
		}
		row, err := latestHealthRow(t.Context(), db, uid, weightRecords)
		if err != nil || row.WeightG != step.want {
			t.Errorf("step %d: %+v %v, want %d", i, row, err, step.want)
		}
	}
}

// A weight without a BMI of its own shows the one that follows from the height.
func TestHealthWeightBMI(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	at := time.Date(2026, 3, 1, 6, 0, 0, 0, time.UTC)
	write := func(entry model.HealthWeightEntry) {
		t.Helper()
		entry.UserID, entry.MeasuredAtUTC, entry.WeightG = uid, at, cmp.Or(entry.WeightG, 70000)
		if err := db.UpsertHealthWeightEntry(t.Context(), &entry); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want float64) {
		t.Helper()
		latest, err := latestHealthRow(t.Context(), db, uid, weightRecords)
		if err != nil || latest.BMI == nil || *latest.BMI != want {
			t.Errorf("latest: %+v %v, want %g", latest, err, want)
		}
		all, err := db.GetHealthWeight(t.Context(), uid, "2026-03-01", "2026-03-01")
		if err != nil || len(all) != 1 || all[0].BMI == nil || *all[0].BMI != want {
			t.Errorf("list: %+v %v, want %g", all, err, want)
		}
	}
	write(model.HealthWeightEntry{SourceType: "manual"})
	if _, err := db.Pool.Exec(t.Context(), `UPDATE users SET height_cm=180 WHERE id=$1`, uid); err != nil {
		t.Fatal(err)
	}
	check(21.6)
	write(model.HealthWeightEntry{SourceType: "garmin", BMI: new(21.53)})
	check(21.53)
	write(model.HealthWeightEntry{SourceType: "manual"}) // the same weight again
	check(21.53)
	// Another source confirms the weight without sending a BMI.
	write(model.HealthWeightEntry{SourceType: "garmin", Origin: model.HealthOrigin{ExportState: "2026-06-01"}})
	check(21.53)
	// The imported BMI does not belong to a corrected weight.
	write(model.HealthWeightEntry{SourceType: "manual_override", WeightG: 90000})
	check(27.8)
	write(model.HealthWeightEntry{SourceType: "manual_override", WeightG: 80000, BMI: new(24.6)})
	check(24.6)
	write(model.HealthWeightEntry{SourceType: "manual_override", WeightG: 90000})
	check(27.8)
}

func TestHealthNightValuesOrder(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	at := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	value := func(ms float64, day string) []model.HealthHRVNightValue {
		return []model.HealthHRVNightValue{{TS: at, RmssdMS: ms, CalendarDate: day, SourceType: "garmin_fit"}}
	}
	for i, batch := range [][]model.HealthHRVNightValue{value(45, ""), value(41, "2026-03-01"), value(47, ""), value(45, "2026-03-01")} {
		if err := db.UpsertHealthHRVNightValuesBatch(t.Context(), uid, batch); err != nil {
			t.Fatal(err)
		}
		var ms float64
		var day *string
		if err := db.Pool.QueryRow(t.Context(), `SELECT rmssd_ms, calendar_date::text FROM health_hrv_night_values WHERE user_id=$1`, uid).Scan(&ms, &day); err != nil {
			t.Fatal(err)
		}
		if want := []float64{45, 45, 47, 47}[i]; ms != want || (day == nil) != (i == 0) {
			t.Errorf("step %d: %v ms on %v", i, ms, day)
		}
	}
}

func TestMonitoringOxygenPair(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	at := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	type reading struct{ pct, confidence *int16 }
	readings := []reading{{new(int16(88)), new(int16(3))}, {new(int16(96)), nil}, {new(int16(96)), new(int16(1))}, {nil, nil}}
	for _, order := range permutations(len(readings)) {
		uid := insertHealthTestUser(t, db, "UTC")
		for _, i := range order {
			if err := db.InsertMonitoringSamples(t.Context(), []model.MonitoringSample{{UserID: uid, TS: at, HeartRate: new(int16(60)), SpO2Pct: readings[i].pct, SpO2Confidence: readings[i].confidence}}); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := db.GetMonitoringSamples(t.Context(), uid, at, at)
		if err != nil || len(rows) != 1 || *rows[0].SpO2Pct != 96 || rows[0].SpO2Confidence == nil || *rows[0].SpO2Confidence != 1 {
			t.Errorf("order %v: %+v %v", order, rows, err)
		}
	}
}

// Without a height in the profile the stored BMI still follows a corrected
// weight, also if both were stored before sources were recorded.
func TestHealthWeightBMIWithoutHeight(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	at := time.Date(2026, 3, 1, 6, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO health_weight_entries (user_id, measured_at_utc, weight_g, bmi, source_type)
		VALUES ($1, $2, 80000, 26, 'garmin')`, uid, at); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		state string
		grams int
		want  float64
	}{{"2026-05-01", 80000, 26}, {"2026-06-01", 70000, 22.8}, {"2026-07-01", 80000, 26}} {
		if err := db.UpsertHealthWeightEntry(t.Context(), &model.HealthWeightEntry{UserID: uid, MeasuredAtUTC: at,
			WeightG: step.grams, SourceType: "garmin", Origin: model.HealthOrigin{ExportState: step.state}}); err != nil {
			t.Fatal(err)
		}
		row, err := latestHealthRow(t.Context(), db, uid, weightRecords)
		if err != nil || row.WeightG != step.grams || row.BMI == nil || *row.BMI != step.want {
			t.Errorf("%s: %+v %v, want BMI %g", step.state, row, err, step.want)
		}
	}
}
