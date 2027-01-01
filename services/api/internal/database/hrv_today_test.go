package database

import (
	"testing"
	"time"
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
