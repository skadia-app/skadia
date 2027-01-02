package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestActivitySportStatsRange(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, wantFrom, wantTo string
		wantErr                          bool
	}{
		{name: "empty"},
		{name: "date bounds", from: "2026-01-02", to: "2026-01-02", wantFrom: "2026-01-02T00:00:00Z", wantTo: "2026-01-02T00:00:00Z"},
		{name: "timestamp bounds", from: "2026-01-02T03:04:05+01:00", to: "2026-01-02T06:07:08+01:00", wantFrom: "2026-01-02T03:04:05+01:00", wantTo: "2026-01-02T06:07:08+01:00"},
		{name: "from only", from: "2026-01-02", wantFrom: "2026-01-02T00:00:00Z"},
		{name: "to only", to: "2026-01-02", wantTo: "2026-01-02T00:00:00Z"},
		{name: "invalid from", from: "not-a-date", wantErr: true},
		{name: "invalid to", to: "not-a-date", wantErr: true},
		{name: "reversed", from: "2026-01-03", to: "2026-01-02", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to, err := parseSportStatsRange(url.Values{"from": {tc.from}, "to": {tc.to}})
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			for _, bound := range []struct {
				got       *database.SportStatsBound
				want, raw string
			}{{from, tc.wantFrom, tc.from}, {to, tc.wantTo, tc.to}} {
				if bound.want == "" {
					if bound.got != nil {
						t.Fatalf("bound = %v, want nil", bound.got)
					}
				} else if bound.got == nil || bound.got.DateOnly != (len(bound.raw) == len(time.DateOnly)) || bound.got.Format(time.RFC3339) != bound.want {
					t.Fatalf("bound = %v, want %s", bound.got, bound.want)
				}
			}
		})
	}
}

// heartRates returns samples at the given seconds after a common start.
func heartRates(bpmAt ...[2]int) []database.HeartRateSample {
	start := time.Date(2026, 4, 1, 8, 0, 0, 0, time.UTC)
	var samples []database.HeartRateSample
	for _, s := range bpmAt {
		samples = append(samples, database.HeartRateSample{Time: start.Add(time.Duration(s[0]) * time.Second), BPM: int16(s[1])})
	}
	return samples
}

// every returns n samples of one value, step seconds apart.
func every(step, n, bpm int) (samples [][2]int) {
	for i := range n {
		samples = append(samples, [2]int{i * step, bpm})
	}
	return samples
}

func TestActivityHRZoneBoundaries(t *testing.T) {
	samples := heartRates([2]int{0, 0}, [2]int{1, -1}, [2]int{2, 119}, [2]int{3, 120}, [2]int{4, 139}, [2]int{5, 140},
		[2]int{6, 159}, [2]int{7, 160}, [2]int{8, 179}, [2]int{9, 180}, [2]int{10, 200}, [2]int{11, 202})
	for _, maxHR := range []int{0, -1} {
		if got := computeHRZones(samples, maxHR); got != nil {
			t.Fatalf("maxHR %d: want nil, got %+v", maxHR, got)
		}
	}
	got := computeHRZones(samples, 200)
	wantSeconds := []int{1, 2, 2, 2, 2}
	wantHigh := []float64{120, 140, 160, 180, 202}
	if len(got) != len(wantSeconds) {
		t.Fatalf("zone count = %d", len(got))
	}
	for i, zone := range got {
		if zone.ZoneType != "hr" || zone.ZoneIndex != i || zone.Seconds != wantSeconds[i] || zone.ZoneHigh == nil || *zone.ZoneHigh != wantHigh[i] {
			t.Fatalf("zone %d = %+v", i, zone)
		}
	}
}

// Zone 0 is below 120 and zone 4 from 180 with a maximum of 200.
func TestActivityHRZonesCountTime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		samples []database.HeartRateSample
		want    map[int]int
	}{
		{"no samples", nil, nil},
		{"no valid sample", heartRates(every(1, 60, 0)...), nil},
		{"every second", heartRates(every(1, 3600, 110)...), map[int]int{0: 3600}},
		// The last sample stands for one second.
		{"every 5 seconds", heartRates(every(5, 720, 110)...), map[int]int{0: 3596}},
		{"variable intervals", heartRates([2]int{0, 110}, [2]int{7, 190}, [2]int{9, 110}, [2]int{10, 110}), map[int]int{0: 9, 4: 2}},
		// A sample stands for at most 10 seconds.
		{"long pause", heartRates([2]int{0, 110}, [2]int{1, 110}, [2]int{1801, 190}, [2]int{1802, 190}), map[int]int{0: 11, 4: 2}},
		{"sensor dropout", heartRates(append(every(1, 5, 110), [2]int{5, 0}, [2]int{30, 0}, [2]int{31, 190})...), map[int]int{0: 14, 4: 1}},
		{"several rows per second", heartRates([2]int{0, 110}, [2]int{0, 0}, [2]int{1, 110}, [2]int{1, 110}, [2]int{2, 190}, [2]int{2, 190}), map[int]int{0: 2, 4: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := map[int]int{}
			for _, zone := range computeHRZones(tc.samples, 200) {
				got[zone.ZoneIndex] = zone.Seconds
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("seconds per zone = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSportTypeStatsLocalBounds(t *testing.T) {
	pool, accounts := strict.Open(t)
	h := Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}
	admin := testdb.Open(t)
	seed := testdb.SeedOutings(t, admin)
	if _, err := admin.Exec(t.Context(), "UPDATE activities SET started_at='2025-12-31T23:15:00Z',timezone='UTC+05:45' WHERE id=$1", seed.Activities["ride"]); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/activities/sport-type-stats?from=2026-01-01&to=2025-12-31T23:30:00Z", nil)
	ctx := dbaccount.As(context.WithValue(req.Context(), middleware.UserIDKey, seed.UserID), seed.UserID)
	rr := httptest.NewRecorder()
	h.GetSportTypeStats(rr, req.WithContext(ctx))
	var result struct {
		Sports []database.SportTypeStatRow `json:"sport_types"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil || len(result.Sports) != 1 || result.Sports[0].SportType != "cycling" || result.Sports[0].Count != 1 {
		t.Errorf("mixed sport bounds: %s (%v)", rr.Body, err)
	}
}
