package handler

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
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
			name:    "typed file keeps the details a connected service added",
			trkType: "cycling",
			info: database.ReprocessInfo{
				SportType: "cycling", SubType: "mountain",
				ParsedSportType: "cycling", ParsedSubType: "mountain",
				IsElectric: true, PlatformLinked: true,
			},
			rewritesSport:   true,
			wantParsedSport: "cycling", wantParsedSub: "mountain",
			wantSport: "cycling", wantSub: "mountain",
			wantElectric: true,
			wantMovingS:  600,
		},
		{
			name:    "typed file keeps the stored commute flag",
			trkType: "cycling",
			info: database.ReprocessInfo{
				SportType: "cycling", ParsedSportType: "cycling", IsCommute: true,
			},
			rewritesSport:   true,
			wantParsedSport: "cycling",
			wantSport:       "cycling",
			wantCommute:     true,
			wantMovingS:     600,
		},
		{
			name:    "typed file without a connected service is used as parsed",
			trkType: "cycling",
			info: database.ReprocessInfo{
				SportType: "cycling", SubType: "mountain",
				ParsedSportType: "cycling", ParsedSubType: "mountain",
				IsElectric: true,
			},
			rewritesSport:   true,
			wantParsedSport: "cycling",
			wantSport:       "cycling",
			wantMovingS:     600,
		},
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

// A summary file still names the flag of the import after the user cleared it.
func TestPrepareReprocessSportKeepsClearedCommute(t *testing.T) {
	data := &model.ActivityData{SportType: "cycling", IsCommute: true}
	info := database.ReprocessInfo{SportType: "cycling", ParsedSportType: "cycling"}

	prepareReprocessSport(data, &info, true, false)

	if data.IsCommute {
		t.Fatal("rewriting the sport brought the cleared commute flag back")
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

// buildReprocessSportTestFIT returns a synthetic untyped (generic) FIT file
// without positions, a speed record every 10 s: 600 s at 3 m/s, then 600 s
// at 0.3 m/s; the device timer runs for all 1200 s. Moving time is 1200 s
// with the placeholder sport's threshold and 600 s with running or cycling.
func buildReprocessSportTestFIT(t *testing.T) []byte {
	t.Helper()
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = start
	messages := []proto.Message{fileID.ToMesg(nil)}
	for off := time.Duration(0); off <= 20*time.Minute; off += 10 * time.Second {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = start.Add(off)
		rec.Speed = 3000 // 3 m/s
		if off > 10*time.Minute {
			rec.Speed = 300 // 0.3 m/s
		}
		messages = append(messages, rec.ToMesg(nil))
	}
	sess := mesgdef.NewSession(nil)
	sess.StartTime = start
	sess.Timestamp = start.Add(20 * time.Minute)
	sess.Sport = typedef.SportGeneric
	sess.TotalElapsedTime = 1_200_000
	sess.TotalTimerTime = 1_200_000
	messages = append(messages, sess.ToMesg(nil))

	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// buildReprocessSportTestTCX returns a synthetic one-lap TCX file of sport
// "Other", a trackpoint every 10 s: 600 s at 3 m/s, then 600 s at 0.3 m/s;
// the lap time is 1200 s. Moving time is 1200 s with the placeholder sport's
// threshold and 600 s with running or cycling.
func buildReprocessSportTestTCX() []byte {
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2"><Activities>`)
	fmt.Fprintf(&sb, `<Activity Sport="Other"><Id>%s</Id><Lap StartTime="%s"><TotalTimeSeconds>1200</TotalTimeSeconds><DistanceMeters>1980</DistanceMeters><Track>`,
		start.Format(time.RFC3339), start.Format(time.RFC3339))
	for off := 0; off <= 1200; off += 10 {
		v := 3.0
		if off > 600 {
			v = 0.3
		}
		fmt.Fprintf(&sb, `<Trackpoint><Time>%s</Time><Extensions><TPX xmlns="http://www.garmin.com/xmlschemas/ActivityExtension/v2"><Speed>%.1f</Speed></TPX></Extensions></Trackpoint>`,
			start.Add(time.Duration(off)*time.Second).Format(time.RFC3339), v)
	}
	sb.WriteString(`</Track></Lap></Activity></Activities></TrainingCenterDatabase>`)
	return []byte(sb.String())
}

// FIT and TCX moving time follow the sport the activity carries after the
// reprocess, as GPX does: a kept platform sport on a sport rewrite and a
// manual sport without one. The device timer (lap time) stays the bound.
func TestPrepareReprocessSportRecomputesDeviceMovingTime(t *testing.T) {
	parsers := map[string]func(t *testing.T) *model.ActivityData{
		"fit": func(t *testing.T) *model.ActivityData {
			data, err := parseFITForReprocess(buildReprocessSportTestFIT(t), "synthetic.fit")
			if err != nil {
				t.Fatalf("parse FIT: %v", err)
			}
			return data
		},
		"tcx": func(t *testing.T) *model.ActivityData {
			data, err := tcximport.ParseTCX(bytes.NewReader(buildReprocessSportTestTCX()), "synthetic.tcx")
			if err != nil {
				t.Fatalf("parse TCX: %v", err)
			}
			return data
		},
	}
	cases := []struct {
		name          string
		info          database.ReprocessInfo
		rewritesSport bool
		wantSport     string
	}{
		{
			name:          "kept platform sport on a sport rewrite",
			info:          database.ReprocessInfo{SportType: "cycling", ParsedSportType: "cycling"},
			rewritesSport: true,
			wantSport:     "cycling",
		},
		{
			name: "manual sport",
			info: database.ReprocessInfo{
				SportType: "running", ParsedSportType: "generic", SportTypeIsManual: true,
			},
			rewritesSport: false,
			wantSport:     "running",
		},
	}
	for format, parse := range parsers {
		for _, tc := range cases {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				data := parse(t)
				if data.MovingTimeS != 1200 {
					t.Fatalf("fixture: parsed MovingTimeS = %d, want 1200", data.MovingTimeS)
				}
				info := tc.info

				sportType, _ := prepareReprocessSport(data, &info, tc.rewritesSport, true)

				if sportType != tc.wantSport {
					t.Fatalf("activity sport = %q, want %q", sportType, tc.wantSport)
				}
				if data.MovingTimeS != 600 {
					t.Fatalf("MovingTimeS = %d, want 600", data.MovingTimeS)
				}
				if data.MovingTimeS > data.ElapsedTimeS {
					t.Fatalf("MovingTimeS %d > ElapsedTimeS %d", data.MovingTimeS, data.ElapsedTimeS)
				}
			})
		}
	}
}
