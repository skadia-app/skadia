package model

import "testing"

func TestTotalsOriginsOrDefault(t *testing.T) {
	cases := []struct {
		format   string
		platform bool
		want     TotalsOrigin
	}{
		{"fit", false, OriginDeviceSession},
		{"FIT", false, OriginDeviceSession},
		{"gpx", false, OriginParserDerived},
		{"tcx", false, OriginParserDerived},
		{"", false, OriginParserDerived},
		{"fit", true, OriginPlatform},
	}
	for _, c := range cases {
		got := TotalsOrigins{}.OrDefault(c.format, c.platform)
		if got.Distance != c.want || got.Elevation != c.want || got.MovingTime != c.want {
			t.Errorf("OrDefault(%q, %v) = %+v, want all %q", c.format, c.platform, got, c.want)
		}
	}

	kept := TotalsOrigins{Distance: OriginEdited, MovingTimeIsElapsedFallback: true}.OrDefault("fit", false)
	if kept.Distance != OriginEdited || kept.Elevation != OriginDeviceSession || !kept.MovingTimeIsElapsedFallback {
		t.Errorf("OrDefault changed set fields: %+v", kept)
	}
}
