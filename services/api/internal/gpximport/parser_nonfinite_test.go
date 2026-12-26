package gpximport

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestParseGPX_CumulativeDistanceLimits(t *testing.T) {
	// Each leg is about 5,565 km. Check both sides of the limit without
	// providing any elevation data.
	var track strings.Builder
	track.WriteString("<gpx><trk><trkseg>")
	for i := range 181 {
		fmt.Fprintf(&track, `<trkpt lat="1" lon="%d"><time>2026-01-01T00:%02d:%02dZ</time></trkpt>`, 10+50*(i%2), i/60, i%60)
		if i == 179 {
			data, err := ParseGPX(strings.NewReader(track.String()+"</trkseg></trk></gpx>"), "synthetic.gpx")
			if err != nil || data.DistanceM < 990_000_000 || data.DistanceM > 1_000_000_000 {
				t.Fatalf("expected long track below limit, got %v", err)
			}
		}
	}
	track.WriteString("</trkseg></trk></gpx>")
	data, err := ParseGPX(strings.NewReader(track.String()), "synthetic.gpx")
	if data != nil || err == nil || !strings.Contains(err.Error(), "distance") {
		t.Fatalf("want distance error without activity, got %v", err)
	}
}

// requireFiniteStreams fails when a parsed stream value is NaN or ±Inf.
func requireFiniteStreams(t *testing.T, pts []model.StreamPoint) {
	t.Helper()
	bad := func(p *float64) bool { return p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0)) }
	for i, p := range pts {
		if bad(p.AltitudeM) || bad(p.SpeedMS) || bad(p.DistanceM) || bad(p.Lat) || bad(p.Lng) {
			t.Fatalf("stream[%d] holds a non-finite value: alt %v speed %v dist %v", i, p.AltitudeM, p.SpeedMS, p.DistanceM)
		}
	}
}

// TestParseGPX_NonFiniteElevationIsAbsent: "Infinity" and "NaN" parse as
// floats; the parser drops them so neither the stream nor the totals
// (gain, loss, max/min elevation) become non-finite.
func TestParseGPX_NonFiniteElevationIsAbsent(t *testing.T) {
	gpxXML := `<?xml version="1.0" encoding="UTF-8"?>
<gpx version="1.1" creator="Test">
  <trk>
    <type>hiking</type>
    <trkseg>
      <trkpt lat="-51.3000" lon="-141.7000"><ele>200.0</ele><time>2026-06-01T10:00:00Z</time></trkpt>
      <trkpt lat="-51.3001" lon="-141.7000"><ele>Infinity</ele><time>2026-06-01T10:00:10Z</time></trkpt>
      <trkpt lat="-51.3002" lon="-141.7000"><ele>NaN</ele><time>2026-06-01T10:00:20Z</time></trkpt>
      <trkpt lat="-51.3003" lon="-141.7000"><ele>-Infinity</ele><time>2026-06-01T10:00:30Z</time></trkpt>
      <trkpt lat="-51.3004" lon="-141.7000">
        <ele>204.0</ele><time>2026-06-01T10:00:40Z</time>
        <extensions><gpxtpx:TrackPointExtension><gpxtpx:atemp>NaN</gpxtpx:atemp></gpxtpx:TrackPointExtension></extensions>
      </trkpt>
    </trkseg>
  </trk>
</gpx>`
	data, err := ParseGPX(strings.NewReader(gpxXML), "synthetic.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	requireFiniteStreams(t, data.Streams)
	for i := 1; i <= 3; i++ {
		if data.Streams[i].AltitudeM != nil {
			t.Fatalf("stream[%d] altitude = %v, want absent", i, *data.Streams[i].AltitudeM)
		}
	}
	if data.Streams[4].TemperatureC != nil {
		t.Fatalf("NaN temperature kept as %d", *data.Streams[4].TemperatureC)
	}
	if _, err := json.Marshal(data); err != nil {
		t.Fatalf("parsed activity is not JSON-serialisable: %v", err)
	}
}
