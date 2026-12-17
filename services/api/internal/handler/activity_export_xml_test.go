package handler

import (
	"bytes"
	"encoding/xml"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityGPXExportPreservesTrackAndOptionalCoordinates(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	title := "Synthetic & track"
	lat, lng, altitude := 1.25, 2.5, 42.0
	activity := &model.Activity{StartedAt: at, Title: &title}
	streams := []model.StreamPoint{
		{Time: at, Lat: &lat, Lng: &lng, AltitudeM: &altitude},
		{Time: at.Add(time.Second), Lat: &lat},
		{Time: at.Add(2 * time.Second), Lng: &lng},
		{Time: at.Add(3 * time.Second), Lat: &lat, Lng: &lng},
	}
	rec := httptest.NewRecorder()
	exportGPX(rec, activity, streams)
	if got := rec.Header().Get("Content-Type"); got != "application/gpx+xml" {
		t.Fatalf("content type = %q", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "activity-2026-01-02.gpx") {
		t.Fatalf("disposition = %q", got)
	}
	var got gpxRoot
	if err := xml.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != "1.1" || got.Trk.Name != title || got.Metadata.Time != at.Format(time.RFC3339) {
		t.Fatalf("GPX metadata = %+v", got)
	}
	points := got.Trk.Seg.Points
	if len(points) != 2 || points[0].Lat != "1.2500000" || points[0].Lon != "2.5000000" {
		t.Fatalf("GPX points = %+v", points)
	}
	if points[0].Ele == nil || *points[0].Ele != "42.0" || points[1].Ele != nil || points[1].Time != streams[3].Time.Format(time.RFC3339) {
		t.Fatalf("optional altitude or point times = %+v", points)
	}
}

func TestActivityTCXExportPreservesTotalsAndPositionlessPoints(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	elapsed, distance := 30, 125.5
	lat, lng := 1.25, 2.5
	hr := int16(140)
	activity := &model.Activity{StartedAt: at, SportType: "cycling", ElapsedTimeS: &elapsed, DistanceM: &distance}
	streams := []model.StreamPoint{
		{Time: at, Lat: &lat, Lng: &lng, DistanceM: &distance, HeartRate: &hr},
		{Time: at.Add(time.Second)},
	}
	rec := httptest.NewRecorder()
	exportTCX(rec, activity, streams)
	if got := rec.Header().Get("Content-Type"); got != "application/vnd.garmin.tcx+xml" {
		t.Fatalf("content type = %q", got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "activity-2026-01-02.tcx") {
		t.Fatalf("disposition = %q", got)
	}
	var got tcxDatabase
	if err := xml.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	lap := got.Activities.Activity.Lap
	if got.Activities.Activity.Sport != "Biking" || lap.TotalTimeSeconds != 30 || lap.DistanceMeters != distance {
		t.Fatalf("TCX metadata = %+v", got.Activities.Activity)
	}
	points := lap.Track.Points
	if len(points) != 2 || points[0].Position == nil || points[1].Position != nil || points[1].DistanceMeters != nil {
		t.Fatalf("TCX points = %+v", points)
	}
	if points[0].Position.LatitudeDegrees != lat || points[0].DistanceMeters == nil || *points[0].DistanceMeters != distance || points[0].HeartRateBpm == nil || points[0].HeartRateBpm.Value != hr {
		t.Fatalf("TCX first point = %+v", points[0])
	}
}

// Keep the expected wire representation independent of the GPX model and encoder.
func TestActivityGPXExportWireFormat(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	title, emptyTitle := "Synthetic <track> & points", ""
	lat, lng, zeroAltitude := 1.23456789, -2.34567891, 0.0
	zeroSensor := int16(0)
	streams := []model.StreamPoint{
		{Time: at, Lat: &lat, Lng: &lng, AltitudeM: &zeroAltitude, HeartRate: &zeroSensor, Cadence: &zeroSensor, TemperatureC: &zeroSensor, PowerW: &zeroSensor},
		{Time: at.Add(time.Second), Lat: &lat},
		{Time: at.Add(2 * time.Second), Lng: &lng},
		{Time: at.Add(3 * time.Second), Lat: &lat, Lng: &lng},
	}
	const populated = `<?xml version="1.0" encoding="UTF-8"?><gpx version="1.1" creator="Skadia" xmlns="http://www.topografix.com/GPX/1/1" xmlns:gpxtpx="http://www.garmin.com/xmlschemas/TrackPointExtension/v1">
  <metadata>
    <time>2026-01-02T03:04:05Z</time>
  </metadata>
  <trk>
    <name>Synthetic &lt;track&gt; &amp; points</name>
    <trkseg>
      <trkpt lat="1.2345679" lon="-2.3456789">
        <ele>0.0</ele>
        <time>2026-01-02T03:04:05Z</time>
        <extensions>
          <gpxtpx:TrackPointExtension>
            <gpxtpx:hr>0</gpxtpx:hr>
            <gpxtpx:cad>0</gpxtpx:cad>
            <gpxtpx:atemp>0</gpxtpx:atemp>
            <gpxtpx:Extensions>
              <power>0</power>
            </gpxtpx:Extensions>
          </gpxtpx:TrackPointExtension>
        </extensions>
      </trkpt>
      <trkpt lat="1.2345679" lon="-2.3456789">
        <time>2026-01-02T03:04:08Z</time>
      </trkpt>
    </trkseg>
  </trk>
</gpx>`
	const empty = `<?xml version="1.0" encoding="UTF-8"?><gpx version="1.1" creator="Skadia" xmlns="http://www.topografix.com/GPX/1/1" xmlns:gpxtpx="http://www.garmin.com/xmlschemas/TrackPointExtension/v1">
  <metadata>
    <time>2026-01-02T03:04:05Z</time>
  </metadata>
  <trk>
    <name>Activity</name>
    <trkseg></trkseg>
  </trk>
</gpx>`
	for _, tc := range []struct {
		name    string
		title   *string
		streams []model.StreamPoint
		want    string
	}{
		{"populated", &title, streams, populated},
		{"nil title and no streams", nil, nil, empty},
		{"empty title and no coordinates", &emptyTitle, streams[1:3], empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			activity := &model.Activity{StartedAt: at, Title: tc.title}
			rec := httptest.NewRecorder()
			exportGPX(rec, activity, tc.streams)
			if got := rec.Body.String(); got != tc.want {
				t.Errorf("HTTP GPX bytes differ: got\n%s\nwant\n%s", got, tc.want)
			}
			var zipped bytes.Buffer
			writeGPXBytes(&zipped, activity, tc.streams)
			if got := zipped.String(); got != tc.want {
				t.Errorf("ZIP GPX bytes differ: got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}
