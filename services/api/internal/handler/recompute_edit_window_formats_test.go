package handler

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic 30-minute cycling recording at 10 s intervals, away from the
// equator and the prime meridian so every position is stored: 3 m/s for the
// first 10 minutes, 0.3 m/s (below the cycling threshold) for the next 10,
// standing for the last 10.
const (
	editWindowBaseLat = 45.0
	editWindowBaseLon = 7.0
	editWindowMPerDeg = 111_320.0
)

type editWindowSample struct {
	at       time.Time
	lat, lon float64
	distance float64
}

// editWindowSamples returns the synthetic recording; offset shifts every
// timestamp (sub-second offsets give fractional timestamps).
func editWindowSamples(offset time.Duration) []editWindowSample {
	var out []editWindowSample
	lat, dist := editWindowBaseLat, 0.0
	for off := 0; off <= 1800; off += 10 {
		step := 0.0
		switch {
		case off == 0:
		case off <= 600:
			step = 30
		case off <= 1200:
			step = 3
		}
		lat += step / editWindowMPerDeg
		dist += step
		out = append(out, editWindowSample{
			at:  editWindowBase.Add(time.Duration(off)*time.Second + offset),
			lat: lat, lon: editWindowBaseLon, distance: dist,
		})
	}
	return out
}

func buildEditWindowGPX(offset time.Duration) []byte {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>cycling</type><trkseg>`)
	for _, s := range editWindowSamples(offset) {
		fmt.Fprintf(&sb, `<trkpt lat="%.8f" lon="%.7f"><ele>10</ele><time>%s</time></trkpt>`,
			s.lat, s.lon, s.at.Format(time.RFC3339Nano))
	}
	sb.WriteString("</trkseg></trk></gpx>")
	return []byte(sb.String())
}

// buildEditWindowTCX returns the recording as TCX with a lap timer of 1500 s:
// the device paused for 5 of the 30 minutes.
func buildEditWindowTCX() []byte {
	samples := editWindowSamples(0)
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2"><Activities>`)
	fmt.Fprintf(&sb, `<Activity Sport="Biking"><Id>%s</Id>`, editWindowBase.Format(time.RFC3339))
	fmt.Fprintf(&sb, `<Lap StartTime="%s"><TotalTimeSeconds>1500</TotalTimeSeconds><DistanceMeters>%.1f</DistanceMeters><Track>`,
		editWindowBase.Format(time.RFC3339), samples[len(samples)-1].distance)
	for _, s := range samples {
		fmt.Fprintf(&sb, `<Trackpoint><Time>%s</Time><Position><LatitudeDegrees>%.8f</LatitudeDegrees><LongitudeDegrees>%.7f</LongitudeDegrees></Position><AltitudeMeters>10</AltitudeMeters><DistanceMeters>%.1f</DistanceMeters><HeartRateBpm><Value>120</Value></HeartRateBpm></Trackpoint>`,
			s.at.Format(time.RFC3339), s.lat, s.lon, s.distance)
	}
	sb.WriteString(`</Track></Lap></Activity></Activities></TrainingCenterDatabase>`)
	return []byte(sb.String())
}

// importedFile stores an original cycling file and imports its streams and
// metrics through a reprocess.
func (f sportFlowFixture) importedFile(t *testing.T, format string, raw []byte) string {
	t.Helper()
	id := f.storedFile(t, format, raw)
	f.reprocess(t, id, "streams", "metrics")
	return id
}

// storedFile stores an original cycling file and an activity row for it.
func (f sportFlowFixture) storedFile(t *testing.T, format string, raw []byte) string {
	t.Helper()
	ctx := context.Background()
	fileID := uuid.NewString()
	name := "synthetic." + format
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO user_files
			(id, user_id, file_type, storage_backend, storage_path,
			 content_type, file_name, size_bytes, has_sidecar, is_renaming, status)
		VALUES ($1, $2, 'activity', 'local', $3, 'application/xml', $4, $5, false, false, 'active')`,
		fileID, f.userID, "/synthetic/"+fileID, name, len(raw)); err != nil {
		t.Fatalf("insert user file: %v", err)
	}
	f.fs.mu.Lock()
	f.fs.blobs[fileID] = raw
	f.fs.mu.Unlock()

	id := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, parsed_sport_type, started_at, file_id,
		                        original_file_format, original_filename)
		VALUES ($1, $2, 'cycling', 'cycling', $3, $4, $5, $6)`,
		id, f.userID, editWindowBase, fileID, format, name); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

// The moving time of a trimmed TCX window follows the window's streams, not
// the device timer of the whole recording.
func TestReprocessTCXWindowIgnoresDeviceTimer(t *testing.T) {
	f := newEditWindowFixture(t)
	for _, tc := range []struct {
		name     string
		from, to time.Duration
		moving   int
	}{
		// 5 minutes at 3 m/s, then a crawl below the threshold.
		{"window with a pause", 5 * time.Minute, 15 * time.Minute, 300},
		// Standing only: the window does not move at all.
		{"standing window", 20 * time.Minute, 30 * time.Minute, 0},
	} {
		id := f.importedFile(t, "tcx", buildEditWindowTCX())
		if whole := f.windowState(t, id); whole.moving != 600 {
			t.Fatalf("imported moving_time_s = %d, want 600 (stream refinement of the 1500 s timer)", whole.moving)
		}
		from, to := editWindowBase.Add(tc.from), editWindowBase.Add(tc.to)
		f.postEdit(t, "trim", id, map[string]string{
			"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
		})
		f.reprocess(t, id, "metrics")
		got := f.windowState(t, id)
		assertWindow(t, tc.name, got, from, to)
		if got.moving != tc.moving {
			t.Errorf("%s: moving_time_s = %d, want %d", tc.name, got.moving, tc.moving)
		}
	}
}

// An activity without trims or splits keeps the values of the parse.
func TestReprocessUneditedActivityUnchanged(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	before := f.windowState(t, id)
	assertWindow(t, "imported", before, editWindowBase, editWindowBase.Add(30*time.Minute))
	if before.moving != 600 {
		t.Errorf("imported moving_time_s = %d, want 600", before.moving)
	}

	f.reprocess(t, id, "metrics", "sport_type")
	after := f.windowState(t, id)
	if after.startedAt != before.startedAt || after.endedAt != before.endedAt ||
		after.elapsed != before.elapsed || after.moving != before.moving ||
		after.distance != before.distance || after.avgSpeed != before.avgSpeed ||
		*after.startLat != *before.startLat || *after.endLat != *before.endLat {
		t.Errorf("reprocess changed an unedited activity: %+v -> %+v", before, after)
	}
}

// A scope that does not write the metric columns still re-parses the file and
// leaves the trimmed window in place.
func TestReprocessTagsScopeKeepsStoredWindow(t *testing.T) {
	f := newEditWindowFixture(t)
	id := f.importedActivity(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.postEdit(t, "trim", id, map[string]string{
		"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
	})
	trimmed := f.windowState(t, id)

	f.reprocess(t, id, "tags")
	got := f.windowState(t, id)
	assertWindow(t, "reprocess tags", got, from, to)
	if got.distance != trimmed.distance || got.moving != trimmed.moving {
		t.Errorf("tags reprocess changed totals: %+v -> %+v", trimmed, got)
	}
}

// A window without positions has no start or end position, not the
// positions of the whole file.
func TestNarrowWithoutPositions(t *testing.T) {
	data := parseReprocessSportTestGPX(t, "cycling")
	data.StartLat, data.StartLng, data.EndLat, data.EndLng = 1, 2, 3, 4
	for i := range data.Streams {
		data.Streams[i].Lat, data.Streams[i].Lng = nil, nil
	}
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	shown, err := activityedit.Narrow(data, editor.Window{From: &from, To: &to}, "cycling", "", false)
	if err != nil {
		t.Fatalf("Narrow: %v", err)
	}
	if shown.StartLat != 0 || shown.StartLng != 0 || shown.EndLat != 0 || shown.EndLng != 0 {
		t.Errorf("positions = (%v,%v) (%v,%v), want none", shown.StartLat, shown.StartLng, shown.EndLat, shown.EndLng)
	}
}

// A window that holds the whole recording keeps the parse (session totals,
// device-bounded moving time).
func TestNarrowWholeRecordingKeepsParse(t *testing.T) {
	data := parseReprocessSportTestGPX(t, "cycling")
	from, to := editWindowBase.Add(-time.Minute), editWindowBase.Add(time.Hour)
	shown, err := activityedit.Narrow(data, editor.Window{From: &from, To: &to}, "cycling", "", false)
	if err != nil {
		t.Fatalf("Narrow: %v", err)
	}
	if !reflect.DeepEqual(shown, data) {
		t.Errorf("whole-recording window changed the parse")
	}
}

// A window with fewer than two positions has no track, so the activity has no
// GPS. A wider one keeps what the file says.
func TestNarrowTooFewPositions(t *testing.T) {
	at := func(second int) time.Time { return editWindowBase.Add(time.Duration(second) * time.Second) }
	for _, tc := range []struct {
		from int
		want bool
	}{{10, true}, {19, true}, {20, false}, {30, false}} {
		data := &model.ActivityData{HasGPS: true, StartedAt: at(0), EndedAt: at(60)}
		for s := range 61 {
			p := model.StreamPoint{Time: at(s), HeartRate: new(int16(120))}
			if s <= 20 {
				p.Lat, p.Lng = new(40+float64(s)*1e-5), new(10.0)
			}
			data.Streams = append(data.Streams, p)
		}
		shown, err := activityedit.Narrow(data, editor.Window{From: new(at(tc.from))}, "cycling", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if shown.HasGPS != tc.want {
			t.Errorf("window from second %d: has GPS %v, want %v", tc.from, shown.HasGPS, tc.want)
		}
	}
}
