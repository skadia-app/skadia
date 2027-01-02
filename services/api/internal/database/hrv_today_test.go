package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestHRVToday(t *testing.T) {
	today := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	type span struct {
		from, to int // days back, from the older one
		value    float64
	}
	for name, tc := range map[string]struct {
		days           []span
		mean, baseline float64 // -1 stands for no value
	}{
		"no days":                         {nil, -1, -1},
		"both":                            {[]span{{66, 7, 50}, {6, 0, 44}}, 44, 50},
		"up to yesterday":                 {[]span{{20, 7, 50}, {6, 1, 44}}, 44, 50},
		"nothing since yesterday":         {[]span{{20, 7, 50}, {6, 2, 44}}, -1, -1},
		"only two recent days":            {[]span{{20, 7, 50}, {1, 0, 44}}, -1, -1},
		"three recent days":               {[]span{{20, 7, 50}, {2, 0, 44}}, 44, 50},
		"six days before":                 {[]span{{12, 7, 50}, {6, 0, 44}}, 44, -1},
		"seven days before":               {[]span{{13, 7, 50}, {6, 0, 44}}, 44, 50},
		"no difference":                   {[]span{{20, 0, 48}}, 48, 48},
		"the recent days do not count in": {[]span{{13, 7, 50}, {6, 0, 100}}, 100, 50},
	} {
		t.Run(name, func(t *testing.T) {
			var days []HRVDay
			for _, s := range tc.days {
				for back := s.from; back >= s.to; back-- {
					days = append(days, HRVDay{Day: today.AddDate(0, 0, -back), RmssdMS: new(s.value)})
				}
			}
			// A day with only a weekly mean says nothing about the day itself.
			days = append(days, HRVDay{Day: today, WeeklyAvgMS: new(99.0)})
			got := hrvToday(days, today)
			var withValue int
			for i, d := range got.Days {
				if want := today.AddDate(0, 0, i-6).Format(time.DateOnly); d.Date != want {
					t.Errorf("day %d = %s, want %s", i, d.Date, want)
				}
				if d.RmssdMS != nil {
					withValue++
				}
			}
			wantDays := 0
			for _, s := range tc.days {
				wantDays += max(0, min(s.from, 6)-s.to+1)
			}
			if len(got.Days) != 7 || withValue != wantDays {
				t.Errorf("%d of %d days have a value, want %d of 7", withValue, len(got.Days), wantDays)
			}
			for what, v := range map[string]struct {
				got  *float64
				want float64
			}{"mean": {got.MeanMS, tc.mean}, "baseline": {got.BaselineMS, tc.baseline}} {
				if v.want < 0 && v.got != nil || v.want >= 0 && (v.got == nil || *v.got != v.want) {
					t.Errorf("%s = %v, want %v", what, v.got, v.want)
				}
			}
		})
	}
}

func TestNewestHRVLimits(t *testing.T) {
	older := `{"baseline_low_upper_ms":40,"baseline_balanced_lower_ms":45,"baseline_balanced_upper_ms":60}`
	for name, tc := range map[string]struct {
		newest string
		want   *HRVLimits
	}{
		"newest counts":      {`{"baseline_low_upper_ms":41,"baseline_balanced_lower_ms":46,"baseline_balanced_upper_ms":61}`, &HRVLimits{41, 46, 61}},
		"no details":         {"", &HRVLimits{40, 45, 60}},
		"one limit missing":  {`{"baseline_low_upper_ms":41,"baseline_balanced_upper_ms":61}`, &HRVLimits{40, 45, 60}},
		"lowest missing":     {`{"baseline_balanced_lower_ms":46,"baseline_balanced_upper_ms":61}`, &HRVLimits{40, 45, 60}},
		"swapped":            {`{"baseline_low_upper_ms":46,"baseline_balanced_lower_ms":41,"baseline_balanced_upper_ms":61}`, &HRVLimits{40, 45, 60}},
		"two equal":          {`{"baseline_low_upper_ms":46,"baseline_balanced_lower_ms":46,"baseline_balanced_upper_ms":61}`, &HRVLimits{40, 45, 60}},
		"unreadable details": {`{"baseline_low_upper_ms":"x"}`, &HRVLimits{40, 45, 60}},
	} {
		t.Run(name, func(t *testing.T) {
			readings := []model.HealthHRVEntry{
				{SeriesKind: model.HRVSnapshot, ExtraData: &older},
				{SeriesKind: model.HRVSnapshot},
				{SeriesKind: model.HRVNightAvg},
			}
			if tc.newest != "" {
				readings[1].ExtraData = &tc.newest
			}
			if got := newestHRVLimits(readings); got == nil || *got != *tc.want {
				t.Errorf("limits = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := newestHRVLimits(nil); got != nil {
		t.Errorf("limits without readings = %+v", got)
	}
}

// The limits come from the device even where a confirmed entry is the value of
// the day, and only from the last seven days.
func TestGetHRVTodayLimits(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	e.exec(`UPDATE users SET timezone = 'UTC' WHERE id = $1`, e.user)
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	insert := func(back, minute int, rmssd float64, source string, lowUpper float64) {
		e.exec(`INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type, extra_data)
			VALUES ($1, $2, $3, $4, CASE WHEN $5::float8 > 0 THEN jsonb_build_object('baseline_low_upper_ms', $5::float8,
			        'baseline_balanced_lower_ms', $5::float8 + 5, 'baseline_balanced_upper_ms', $5::float8 + 20) END)`,
			e.user, today.AddDate(0, 0, -back).Add(time.Duration(minute)*time.Minute), rmssd, source, lowUpper)
	}
	read := func() *HRVToday {
		t.Helper()
		got, err := db.GetHRVToday(dbaccount.As(t.Context(), e.user), e.user)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	insert(7, 1, 50, "garmin_fit", 30)
	insert(3, 1, 50, "garmin_fit", 0)
	if got := read(); got.Limits != nil || got.Days[3].RmssdMS == nil || got.Days[6].RmssdMS != nil {
		t.Fatalf("without limits in the last seven days: %+v", got)
	}
	insert(6, 1, 50, "garmin_fit", 35)
	insert(2, 1, 50, "garmin_fit", 40)
	confirmed := hrvReading{at: today.AddDate(0, 0, -2).Add(2 * time.Minute).Format(time.RFC3339), source: "manual_override", rmssd: 70}
	confirmed.write(t, e.db, e.user)
	got := read()
	if got.Limits == nil || *got.Limits != (HRVLimits{40, 45, 60}) {
		t.Errorf("limits = %+v", got.Limits)
	}
	if v := got.Days[4].RmssdMS; v == nil || *v != 70 {
		t.Errorf("value of the day, want the confirmed 70, got %+v", got.Days)
	}
}
