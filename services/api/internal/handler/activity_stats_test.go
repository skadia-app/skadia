package handler

import (
	"net/url"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivitySportStatsRange(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, wantFrom, wantTo string
		wantErr                          bool
	}{
		{name: "empty"},
		{name: "date bounds", from: "2026-01-02", to: "2026-01-02", wantFrom: "2026-01-02T00:00:00Z", wantTo: "2026-01-02T23:59:59Z"},
		{name: "timestamp bounds", from: "2026-01-02T03:04:05+01:00", to: "2026-01-02T06:07:08+01:00", wantFrom: "2026-01-02T03:04:05+01:00", wantTo: "2026-01-02T06:07:08+01:00"},
		{name: "from only", from: "2026-01-02", wantFrom: "2026-01-02T00:00:00Z"},
		{name: "to only", to: "2026-01-02", wantTo: "2026-01-02T23:59:59Z"},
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
				got  *time.Time
				want string
			}{{from, tc.wantFrom}, {to, tc.wantTo}} {
				if bound.want == "" {
					if bound.got != nil {
						t.Fatalf("bound = %v, want nil", bound.got)
					}
				} else if bound.got == nil || bound.got.Format(time.RFC3339) != bound.want {
					t.Fatalf("bound = %v, want %s", bound.got, bound.want)
				}
			}
		})
	}
}

func TestActivityHRZonesPreserveBoundaryAndMissingSampleBehavior(t *testing.T) {
	streams := []model.StreamPoint{{}}
	for _, hr := range []int16{0, -1, 119, 120, 139, 140, 159, 160, 179, 180, 200, 202} {
		streams = append(streams, model.StreamPoint{HeartRate: &hr})
	}
	for _, maxHR := range []int{0, -1} {
		if got := computeHRZones(streams, maxHR); got != nil {
			t.Fatalf("maxHR %d: want nil, got %+v", maxHR, got)
		}
	}
	got := computeHRZones(streams, 200)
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
	if got := computeHRZones(nil, 200); got != nil {
		t.Fatalf("empty stream: want nil, got %+v", got)
	}
}
