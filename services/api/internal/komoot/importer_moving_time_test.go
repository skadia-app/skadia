package komoot

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importmetrics"
)

// buildKomootMovingTimeTestGPX returns a synthetic untyped GPX track in the
// mid-Atlantic (no real place), one point every 10 s: 600 s at ~3 m/s,
// 600 s at ~0.3 m/s, then 600 s without moving.
func buildKomootMovingTimeTestGPX() []byte {
	const (
		baseLon = -30.0
		mPerDeg = 111_320.0
	)
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><trkseg>`)
	lat := 0.0
	for off := 0; off <= 1800; off += 10 {
		switch {
		case off == 0:
		case off <= 600:
			lat += 30.0 / mPerDeg
		case off <= 1200:
			lat += 3.0 / mPerDeg
		}
		fmt.Fprintf(&sb, `<trkpt lat="%.8f" lon="%.7f"><ele>10</ele><time>%s</time></trkpt>`,
			lat, baseLon, start.Add(time.Duration(off)*time.Second).Format(time.RFC3339))
	}
	sb.WriteString("</trkseg></trk></gpx>")
	return []byte(sb.String())
}

// The platform GPX has no track type, so the parser computes moving time for
// the unknown sport. Once the platform sport is applied, moving time must
// follow that sport's threshold: the ~0.3 m/s stretch is below the cycling
// threshold and must not count.
func TestPlatformSportMappingRecomputesGPXMovingTime(t *testing.T) {
	data, mapping, mapped := activityDataFromKomootTourWithRecorder(Tour{
		ID:    7,
		Type:  "tour_recorded",
		Sport: "touringbicycle",
	}, buildKomootMovingTimeTestGPX(), "gpx", "user-1", func(importmetrics.Source) {})
	if !mapped {
		t.Fatal("platform sport not mapped")
	}
	if data.SportType != "unknown" {
		t.Fatalf("parsed SportType = %q, want unknown", data.SportType)
	}

	applyKomootSportMapping(data, mapping)

	if data.SportType != "cycling" {
		t.Fatalf("SportType = %q, want cycling", data.SportType)
	}
	if data.MovingTimeS != 600 {
		t.Fatalf("MovingTimeS = %d, want 600", data.MovingTimeS)
	}
}
