package gpximport

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// buildMovingTimeTestGPX returns a synthetic GPX track in the mid-Atlantic
// (no real place) with one point every 10 s: movingSecs at about 3 m/s
// northwards, then stillSecs without moving. trkType is written as <type>
// when non-empty.
func buildMovingTimeTestGPX(trkType string, movingSecs, stillSecs int) string {
	const (
		baseLat = 0.0
		baseLon = -30.0
		step    = 10               // seconds between points
		dLat    = 30.0 / 111_320.0 // ~30 m per step = ~3 m/s
	)
	start := time.Date(2021, 5, 2, 8, 0, 0, 0, time.UTC)

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk>`)
	if trkType != "" {
		fmt.Fprintf(&sb, "<type>%s</type>", trkType)
	}
	sb.WriteString("<trkseg>")
	lat := baseLat
	for off := 0; off <= movingSecs+stillSecs; off += step {
		if off > 0 && off <= movingSecs {
			lat += dLat
		}
		fmt.Fprintf(&sb, `<trkpt lat="%.7f" lon="%.7f"><ele>10</ele><time>%s</time></trkpt>`,
			lat, baseLon, start.Add(time.Duration(off)*time.Second).Format(time.RFC3339))
	}
	sb.WriteString("</trkseg></trk></gpx>")
	return sb.String()
}

// A GPX without a track type resolves to the unknown sport. Standing still
// must not count as moving time.
func TestParseGPX_UntypedTrackExcludesStandstillFromMovingTime(t *testing.T) {
	data, err := ParseGPX(strings.NewReader(buildMovingTimeTestGPX("", 600, 600)), "untyped.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	if data.SportType != "unknown" {
		t.Fatalf("SportType = %q, want unknown", data.SportType)
	}
	if data.ElapsedTimeS != 1200 {
		t.Fatalf("ElapsedTimeS = %d, want 1200", data.ElapsedTimeS)
	}
	if data.MovingTimeS != 600 {
		t.Fatalf("MovingTimeS = %d, want 600", data.MovingTimeS)
	}
}
