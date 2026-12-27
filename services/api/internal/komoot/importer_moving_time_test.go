package komoot

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/importmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
	data, mapping, mapped, _ := activityDataFromKomootTourWithRecorder(Tour{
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

	reportedSport(mapping).Apply(data)

	if data.SportType != "cycling" {
		t.Fatalf("SportType = %q, want cycling", data.SportType)
	}
	if data.MovingTimeS != 600 {
		t.Fatalf("MovingTimeS = %d, want 600", data.MovingTimeS)
	}
}

// buildKomootMovingTimeTestFIT returns a synthetic untyped (generic) FIT file
// without positions, a speed record every 10 s: 600 s at 3 m/s, then 600 s
// at 0.3 m/s. The device timer runs for all 1200 s.
func buildKomootMovingTimeTestFIT(t *testing.T, start time.Time, extra ...proto.Message) []byte {
	t.Helper()

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = start
	messages := append([]proto.Message{fileID.ToMesg(nil)}, extra...)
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

// A platform FIT download without a sport is refined with the placeholder
// sport's threshold at parse time. Once the platform sport is applied, moving
// time follows that sport, still bounded by the device timer.
func TestPlatformSportMappingRecomputesFITMovingTime(t *testing.T) {
	data, mapping, mapped, _ := activityDataFromKomootTourWithRecorder(Tour{
		ID:    8,
		Type:  "tour_recorded",
		Sport: "touringbicycle",
	}, buildKomootMovingTimeTestFIT(t, time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)), "fit", "user-1", func(importmetrics.Source) {})
	if !mapped {
		t.Fatal("platform sport not mapped")
	}
	if data.FileFormat != "fit" {
		t.Fatalf("FileFormat = %q, want fit", data.FileFormat)
	}
	if data.MovingTimeS != 1200 {
		t.Fatalf("parsed MovingTimeS = %d, want 1200", data.MovingTimeS)
	}

	reportedSport(mapping).Apply(data)

	if data.SportType != "cycling" {
		t.Fatalf("SportType = %q, want cycling", data.SportType)
	}
	if data.MovingTimeS != 600 {
		t.Fatalf("MovingTimeS = %d, want 600", data.MovingTimeS)
	}
}

func TestTourToActivityDataTotalsOrigins(t *testing.T) {
	mapping := SportMapping{SportType: "cycling"}

	fallback := tourToActivityDataFromMapping(Tour{Distance: 5000, ElevationUp: 80, Duration: 1800}, mapping, true)
	o := fallback.TotalsOrigins
	if o.Distance != model.OriginPlatform || o.Elevation != model.OriginPlatform || o.MovingTime != model.OriginPlatform || !o.MovingTimeIsElapsedFallback {
		t.Fatalf("fallback origins = %+v, want platform with elapsed fallback", o)
	}

	measured := tourToActivityDataFromMapping(Tour{Distance: 5000, Duration: 1800, TimeInMotion: 1500}, mapping, true)
	o = measured.TotalsOrigins
	if o.MovingTime != model.OriginPlatform || o.MovingTimeIsElapsedFallback {
		t.Fatalf("measured origins = %+v, want platform without fallback", o)
	}
	if o.Elevation != "" {
		t.Fatalf("elevation origin = %q, want empty without a platform value", o.Elevation)
	}
}

func TestTourSummaryHasNoDeviceTimer(t *testing.T) {
	start := time.Date(2022, 7, 17, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		duration            int64
		moving              float64
		elapsed, wantMoving int
	}{
		{7200, 1800, 7200, 1800},
		{4500, 0, 4500, 4500},
		{0, 1100, 1100, 1100},
	} {
		data := tourToActivityData(Tour{Date: start, Sport: "hike", Duration: tc.duration, TimeInMotion: tc.moving})
		if data.ElapsedTimeS != tc.elapsed || data.TimerTimeS != nil || data.MovingTimeS != tc.wantMoving || !data.EndedAt.Equal(start.Add(time.Duration(tc.elapsed)*time.Second)) {
			t.Errorf("duration=%d moving=%v: total=%d timer=%v end=%v", tc.duration, tc.moving, data.ElapsedTimeS, data.TimerTimeS, data.EndedAt)
		}
	}
}

func TestTourRecordingProfile(t *testing.T) {
	params := testTourImport(t, "local", "")
	start := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
	profile := mesgdef.NewUserProfile(nil)
	profile.Height, profile.Age, profile.Weight = 168, 30, 710
	first := buildKomootMovingTimeTestFIT(t, start, profile.ToMesg(nil))
	profile.Height = 172
	second := buildKomootMovingTimeTestFIT(t, start.AddDate(0, 0, 1), profile.ToMesg(nil))
	client := testTourClient(func(req *http.Request) (*http.Response, error) {
		body := []byte(`{"_embedded":{"tours":[
			{"id":91,"type":"tour_recorded","date":"2021-06-13T07:00:00Z","sport":"touringbicycle"},
			{"id":92,"type":"tour_recorded","date":"2021-06-14T07:00:00Z","sport":"touringbicycle"}
		]},"page":{"totalPages":1}}`)
		switch req.URL.Path {
		case fmt.Sprintf(tourFIT, 91):
			body = first
		case fmt.Sprintf(tourFIT, 92):
			body = second
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	result, err := (&ActivitiesImporter{Client: client}).Import(t.Context(), params)
	if err != nil || result.Imported != 2 {
		t.Fatalf("import: %+v, %v", result, err)
	}
	p, err := params.DB.GetUserProfile(t.Context(), params.UserID)
	if err != nil || p.HeightCm == nil || *p.HeightCm != 172 || p.BirthDate == nil || p.BirthDate.Format(time.DateOnly) != "1991-01-01" || p.WeightKg != nil {
		t.Fatalf("profile of an old tour: %+v, %v", p, err)
	}
}
