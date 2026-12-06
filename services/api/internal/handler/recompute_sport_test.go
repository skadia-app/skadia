package handler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// buildReprocessSportTestGPX returns a synthetic GPX track in the
// mid-Atlantic (no real place), one point every 10 s: 600 s at ~3 m/s,
// 600 s at ~0.3 m/s, then 600 s without moving. trkType is written as <type>
// when non-empty. Moving time is 1200 s with the unknown sport's threshold
// and 600 s with the cycling or running threshold.
func buildReprocessSportTestGPX(trkType string) []byte {
	const (
		baseLon = -30.0
		mPerDeg = 111_320.0
	)
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk>`)
	if trkType != "" {
		fmt.Fprintf(&sb, "<type>%s</type>", trkType)
	}
	sb.WriteString("<trkseg>")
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

func parseReprocessSportTestGPX(t *testing.T, trkType string) *model.ActivityData {
	t.Helper()
	data, err := gpximport.ParseGPX(bytes.NewReader(buildReprocessSportTestGPX(trkType)), "synthetic.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	return data
}

func TestPrepareReprocessSport(t *testing.T) {
	tests := []struct {
		name          string
		trkType       string
		info          database.ReprocessInfo
		rewritesSport bool

		wantParsedSport string // data.SportType: written to parsed_sport_type (and sport_type when rewritten)
		wantParsedSub   string
		wantSport       string // tuple the activity carries after the reprocess
		wantSub         string
		wantElectric    bool
		wantIndoor      bool
		wantVirtual     bool
		wantCommute     bool
		wantMovingS     int
	}{
		{
			name:    "untyped file keeps the platform sport and modifiers on a sport rewrite",
			trkType: "",
			info: database.ReprocessInfo{
				SportType: "cycling", SubType: "mountain",
				ParsedSportType: "cycling", ParsedSubType: "mountain",
				IsElectric: true, IsVirtual: true, IsCommute: true,
			},
			rewritesSport:   true,
			wantParsedSport: "cycling", wantParsedSub: "mountain",
			wantSport: "cycling", wantSub: "mountain",
			wantElectric: true, wantVirtual: true, wantCommute: true,
			wantMovingS: 600,
		},
		{
			name:    "untyped file keeps the stored indoor flag",
			trkType: "",
			info: database.ReprocessInfo{
				SportType: "running", ParsedSportType: "running", IsIndoor: true,
			},
			rewritesSport:   true,
			wantParsedSport: "running",
			wantSport:       "running",
			wantIndoor:      true,
			wantMovingS:     600,
		},
		{
			name:    "untyped file falls back to the stored sport when the parsed reference was lost",
			trkType: "",
			info: database.ReprocessInfo{
				SportType: "cycling", ParsedSportType: "unknown",
			},
			rewritesSport:   true,
			wantParsedSport: "cycling",
			wantSport:       "cycling",
			wantMovingS:     600,
		},
		{
			name:    "untyped file keeps the parsed reference when only metrics are reprocessed",
			trkType: "",
			info: database.ReprocessInfo{
				SportType: "cycling", ParsedSportType: "cycling",
			},
			rewritesSport:   false,
			wantParsedSport: "cycling",
			wantSport:       "cycling",
			wantMovingS:     600,
		},
		{
			name:    "manual sport stays and the system reference is kept",
			trkType: "",
			info: database.ReprocessInfo{
				SportTypeIsManual: true,
				SportType:         "running",
				ParsedSportType:   "cycling",
			},
			rewritesSport:   false,
			wantParsedSport: "cycling",
			wantSport:       "running",
			wantMovingS:     600,
		},
		{
			name:    "manual sport is never used as the system reference",
			trkType: "",
			info: database.ReprocessInfo{
				SportTypeIsManual: true,
				SportType:         "running",
				ParsedSportType:   "unknown",
			},
			rewritesSport:   false,
			wantParsedSport: "unknown",
			wantSport:       "running",
			wantMovingS:     600,
		},
		{
			name:    "untyped file without a known stored sport stays unknown",
			trkType: "",
			info: database.ReprocessInfo{
				SportType: "unknown", ParsedSportType: "unknown",
			},
			rewritesSport:   true,
			wantParsedSport: "unknown",
			wantSport:       "unknown",
			wantMovingS:     1200,
		},
		{
			name:    "typed file rewrites the stored sport",
			trkType: "running",
			info: database.ReprocessInfo{
				SportType: "cycling", ParsedSportType: "cycling", IsElectric: true,
			},
			rewritesSport:   true,
			wantParsedSport: "running",
			wantSport:       "running",
			wantMovingS:     600,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := parseReprocessSportTestGPX(t, tc.trkType)
			if tc.trkType == "" && data.SportType != "unknown" {
				t.Fatalf("fixture: parsed sport = %q, want unknown", data.SportType)
			}
			info := tc.info

			sportType, subType := prepareReprocessSport(data, &info, tc.rewritesSport, true)

			if data.SportType != tc.wantParsedSport || data.SubType != tc.wantParsedSub {
				t.Errorf("parsed tuple = (%q, %q), want (%q, %q)", data.SportType, data.SubType, tc.wantParsedSport, tc.wantParsedSub)
			}
			if sportType != tc.wantSport || subType != tc.wantSub {
				t.Errorf("activity tuple = (%q, %q), want (%q, %q)", sportType, subType, tc.wantSport, tc.wantSub)
			}
			if data.IsElectric != tc.wantElectric || data.IsIndoor != tc.wantIndoor ||
				data.IsVirtual != tc.wantVirtual || data.IsCommute != tc.wantCommute {
				t.Errorf("modifiers electric=%v indoor=%v virtual=%v commute=%v, want %v %v %v %v",
					data.IsElectric, data.IsIndoor, data.IsVirtual, data.IsCommute,
					tc.wantElectric, tc.wantIndoor, tc.wantVirtual, tc.wantCommute)
			}
			if data.MovingTimeS != tc.wantMovingS {
				t.Errorf("MovingTimeS = %d, want %d", data.MovingTimeS, tc.wantMovingS)
			}
		})
	}
}

// Moving time is only recomputed when a metric write follows.
func TestPrepareReprocessSportLeavesMovingTimeWithoutMetricWrite(t *testing.T) {
	data := parseReprocessSportTestGPX(t, "")
	parsedMoving := data.MovingTimeS
	info := database.ReprocessInfo{SportType: "cycling", ParsedSportType: "cycling"}

	prepareReprocessSport(data, &info, false, false)

	if data.MovingTimeS != parsedMoving {
		t.Fatalf("MovingTimeS = %d, want parsed %d", data.MovingTimeS, parsedMoving)
	}
}

// Without stored reprocess info the parsed tuple is used unchanged.
func TestPrepareReprocessSportWithoutInfo(t *testing.T) {
	data := parseReprocessSportTestGPX(t, "")

	sportType, _ := prepareReprocessSport(data, nil, false, true)

	if sportType != "unknown" || data.SportType != "unknown" {
		t.Fatalf("tuple = %q / parsed %q, want unknown", sportType, data.SportType)
	}
	if data.MovingTimeS != 1200 {
		t.Fatalf("MovingTimeS = %d, want 1200", data.MovingTimeS)
	}
}

// Stage 1 and the .meta companion get the sport and modifiers the activity
// carries after the reprocess; the parsed data keeps the reference tuple.
func TestReprocessFinalActivityData(t *testing.T) {
	t.Run("manual sport", func(t *testing.T) {
		data := parseReprocessSportTestGPX(t, "cycling")
		info := database.ReprocessInfo{
			SportTypeIsManual: true, SportType: "running", SubType: "trail",
			ParsedSportType: "cycling", IsIndoor: true, IsCommute: true,
		}
		sportType, subType := prepareReprocessSport(data, &info, false, true)

		final := reprocessFinalActivityData(data, &info, false, sportType, subType)

		if final.SportType != "running" || final.SubType != "trail" {
			t.Errorf("final tuple = (%q, %q), want (running, trail)", final.SportType, final.SubType)
		}
		if !final.IsIndoor || !final.IsCommute || final.IsElectric || final.IsVirtual {
			t.Errorf("final modifiers indoor=%v commute=%v electric=%v virtual=%v, want stored true true false false",
				final.IsIndoor, final.IsCommute, final.IsElectric, final.IsVirtual)
		}
		if data.SportType != "cycling" || data.IsIndoor || data.IsCommute {
			t.Errorf("parsed data changed: sport %q indoor=%v commute=%v", data.SportType, data.IsIndoor, data.IsCommute)
		}
		if final.MovingTimeS != data.MovingTimeS || final.StartedAt != data.StartedAt {
			t.Errorf("final metrics differ from parsed data")
		}
	})
	t.Run("sport rewritten from the file", func(t *testing.T) {
		data := parseReprocessSportTestGPX(t, "running")
		info := database.ReprocessInfo{SportType: "cycling", ParsedSportType: "cycling", IsElectric: true}
		sportType, subType := prepareReprocessSport(data, &info, true, true)

		final := reprocessFinalActivityData(data, &info, true, sportType, subType)

		if final.SportType != "running" || final.IsElectric {
			t.Errorf("final = %q electric=%v, want running electric=false", final.SportType, final.IsElectric)
		}
	})
}
