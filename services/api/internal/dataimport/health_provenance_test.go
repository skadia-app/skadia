package dataimport

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestHealthProvenance(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	valid := `"resting_heart_rate":{"source":"garmin_fit","at":1778400000000000}`
	for name, tc := range map[string]struct{ meta, want string }{
		"complete": {
			`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-09","pos":["A.json",3]},"fit_offset":-7200,"date_only":true,"key":"date:2026-05-01"}`,
			`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-09","pos":["A.json",3]},"fit_offset":-7200,"date_only":true,"key":"date:2026-05-01"}`,
		},
		"flags":           {`{"total_steps":{"source":"garmin","provisional":true,"legacy":true}}`, `{"total_steps":{"source":"garmin","provisional":true,"legacy":true}}`},
		"unknown field":   {`{` + valid + `,"heart":{"source":"garmin"}}`, `{` + valid + `}`},
		"unknown part":    {`{` + valid + `,"total_steps":{"source":"garmin","rank":99}}`, `{` + valid + `}`},
		"no source":       {`{` + valid + `,"total_steps":{"at":5}}`, `{` + valid + `}`},
		"future reading":  {`{` + valid + `,"total_steps":{"source":"garmin","at":1810000000000000}}`, `{` + valid + `}`},
		"future export":   {`{` + valid + `,"total_steps":{"source":"garmin","export":"2027-01-01"}}`, `{` + valid + `}`},
		"day with a time": {`{"total_steps":{"source":"garmin","export":"2026-05-09T00:05:00"}}`, `{"total_steps":{"source":"garmin","export":"2026-05-09T00:05:00"}}`},
		"future time":     {`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-12T00:00:00"}}`, `{` + valid + `}`},
		"time in a zone":  {`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-09T00:05:00Z"}}`, `{` + valid + `}`},
		"time fraction":   {`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-09T00:05:00.5"}}`, `{` + valid + `}`},
		"short hour":      {`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-09T0:05:00"}}`, `{` + valid + `}`},
		"time in minutes": {`{` + valid + `,"total_steps":{"source":"garmin","export":"2026-05-09T00:05"}}`, `{` + valid + `}`},
		"state no text":   {`{` + valid + `,"total_steps":{"source":"garmin","export":20260509}}`, `{` + valid + `}`},
		"wrong types":     {`{` + valid + `,"total_steps":{"source":"garmin","at":"now"},"fit_offset":"x","date_only":"yes","key":4}`, `{` + valid + `}`},
		"wrong position":  {`{` + valid + `,"total_steps":{"source":"garmin","pos":["A.json"]}}`, `{` + valid + `}`},
		"offset too wide": {`{` + valid + `,"fit_offset":90000}`, `{` + valid + `}`},
		"not an object":   {`[1]`, `null`},
		"nothing valid":   {`{"total_steps":7}`, `null`},
	} {
		t.Run(name, func(t *testing.T) {
			var meta, want any
			if err := json.Unmarshal([]byte(tc.meta), &meta); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{"metric_meta": meta, "resting_heart_rate": 50.0, "total_steps": nil}
			if got := healthProvenance(row, now); !reflect.DeepEqual(got, want) {
				t.Errorf("got %v, want %v", got, want)
			}
		})
	}
}

// Restoring an export must keep both the values and their recorded sources, so
// later imports decide as they would have in the original account.
func TestHealthProvenanceRoundTrip(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	const meta = `{"resting_heart_rate": {"at": 1778400000000000, "source": "garmin_fit"}, "resting_heart_rate_7d_avg": {"export": "2026-05-09T08:15:00", "source": "garmin"}}`
	src := openZipSource(t, buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"health_daily_summary":    {"user_id", "calendar_date", "source_type", "resting_heart_rate", "resting_heart_rate_7d_avg", "metric_meta"},
			"health_hrv_night_values": {"user_id", "ts", "rmssd_ms", "source_type", "calendar_date"},
		},
		extraFiles: map[string][]byte{
			"data/health/health_daily_summary.json": []byte(`[
 {"user_id":"x","calendar_date":"2026-05-01","source_type":"garmin","resting_heart_rate":50,"resting_heart_rate_7d_avg":53,"metric_meta":` + meta + `},
 {"user_id":"x","calendar_date":"2026-05-02","source_type":"garmin","resting_heart_rate":51}]`),
			"data/health/health_hrv_night_values.json": []byte(`[{"user_id":"x","ts":"2026-05-01T02:00:00Z","rmssd_ms":44,"source_type":"garmin_fit","calendar_date":"2026-05-01"}]`),
		},
	}))
	if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws('|', calendar_date, resting_heart_rate, resting_heart_rate_7d_avg, metric_meta), E'\n' ORDER BY calendar_date)
		FROM health_daily_summary WHERE user_id=$1`, userID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "2026-05-01|50|53|" + meta + "\n2026-05-02|51"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	var day string
	if err := pool.QueryRow(t.Context(), `SELECT calendar_date::text FROM health_hrv_night_values WHERE user_id=$1`, userID).Scan(&day); err != nil || day != "2026-05-01" {
		t.Errorf("night: %q %v", day, err)
	}
}
