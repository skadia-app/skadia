package gpximport

import (
	"math"
	"strings"
	"testing"
)

func TestParseGPX_ConsolidatesSameSecondBeforeStatsAndFiltersNullIsland(t *testing.T) {
	// Contains:
	// - t0 duplicated with complementary GPS + HR, plus conflicting HR (150 wins)
	// - t0.500 distinct sub-second point (must be preserved!)
	// - t+1s null-island (0,0) spike (must be excluded from track & stream lat/lng)
	// - t+2s normal point
	gpxXML := `<?xml version="1.0" encoding="UTF-8"?>
<gpx version="1.1" creator="Test">
  <trk>
    <type>cycling</type>
    <trkseg>
      <trkpt lat="47.0000" lon="11.0000">
        <ele>500.0</ele>
        <time>2026-06-01T10:00:00Z</time>
        <extensions><gpxtpx:TrackPointExtension><gpxtpx:hr>140</gpxtpx:hr></gpxtpx:TrackPointExtension></extensions>
      </trkpt>
      <trkpt lat="47.0000" lon="11.0000">
        <ele>500.0</ele>
        <time>2026-06-01T10:00:00Z</time>
        <extensions><gpxtpx:TrackPointExtension><gpxtpx:hr>150</gpxtpx:hr></gpxtpx:TrackPointExtension></extensions>
      </trkpt>
      <trkpt lat="47.00005" lon="11.0000">
        <ele>501.0</ele>
        <time>2026-06-01T10:00:00.500Z</time>
        <extensions><gpxtpx:TrackPointExtension><gpxtpx:hr>155</gpxtpx:hr></gpxtpx:TrackPointExtension></extensions>
      </trkpt>
      <trkpt lat="0.0" lon="0.0">
        <ele>502.0</ele>
        <time>2026-06-01T10:00:01Z</time>
        <extensions><gpxtpx:TrackPointExtension><gpxtpx:hr>160</gpxtpx:hr></gpxtpx:TrackPointExtension></extensions>
      </trkpt>
      <trkpt lat="47.00020" lon="11.0000">
        <ele>505.0</ele>
        <time>2026-06-01T10:00:02Z</time>
        <extensions><gpxtpx:TrackPointExtension><gpxtpx:hr>175</gpxtpx:hr></gpxtpx:TrackPointExtension></extensions>
      </trkpt>
    </trkseg>
  </trk>
</gpx>`

	data, err := ParseGPX(strings.NewReader(gpxXML), "test.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	// 4 distinct timestamps: t0, t0.500, t+1s, t+2s
	if len(data.Streams) != 4 {
		t.Fatalf("streams len = %d, want 4", len(data.Streams))
	}
	if data.MaxHeartRate != 175 {
		t.Errorf("maximum heart rate = %d, want 175", data.MaxHeartRate)
	}
	// 3 valid GPS track points (t+1s (0,0) filtered out)
	if len(data.TrackPoints) != 3 {
		t.Fatalf("track points len = %d, want 3", len(data.TrackPoints))
	}
	// AvgHeartRate must be computed AFTER consolidation: (150 + 155 + 160 + 175) / 4 = 160.0
	// (NOT polluted by the superseded 140 duplicate!)
	if math.Abs(data.AvgHeartRate-160.0) > 1e-6 {
		t.Fatalf("AvgHeartRate = %.2f, want 160.00 (pre-consolidation duplicate polluted stats)", data.AvgHeartRate)
	}
	if data.Streams[2].Lat != nil || data.Streams[2].Lng != nil {
		t.Fatalf("(0,0) spike not filtered from stream point")
	}

	// Speed at t+2s MUST divide the 1.5s displacement (t+0.5s -> t+2s, ~16.68m)
	// by 1.5s (~11.12 m/s), NOT by 1.0s (~16.68 m/s) after the nulled (0,0) row!
	if data.Streams[3].SpeedMS == nil {
		t.Fatalf("expected SpeedMS on streams[3]")
	}
	if math.Abs(*data.Streams[3].SpeedMS-11.12) > 0.25 {
		t.Fatalf("streams[3].SpeedMS = %.2f m/s, want ~11.12 m/s (dt inflated after null-island spike)", *data.Streams[3].SpeedMS)
	}
	if math.Abs(data.MaxSpeedMS-11.12) > 0.25 {
		t.Fatalf("MaxSpeedMS = %.2f m/s, want ~11.12 m/s", data.MaxSpeedMS)
	}
	// MovingTimeS across 2.0s total (with a 0.5s sub-second interval) must be <= 2s, never doubled to 3s.
	if data.MovingTimeS <= 0 || data.MovingTimeS > 2 {
		t.Fatalf("MovingTimeS = %d, want 1..2", data.MovingTimeS)
	}
}

func TestParseGPX_ClockJumpNeverYieldsNegativeElapsedOrMovingTime(t *testing.T) {
	gpxXML := `<?xml version="1.0" encoding="UTF-8"?>
<gpx version="1.1" creator="Test">
  <trk>
    <type>cycling</type>
    <trkseg>
      <trkpt lat="47.0000" lon="11.0000"><time>2026-06-01T10:05:00Z</time></trkpt>
      <trkpt lat="47.0001" lon="11.0000"><time>2026-06-01T10:05:01Z</time></trkpt>
      <trkpt lat="47.0002" lon="11.0000"><time>2026-06-01T10:00:00Z</time></trkpt>
      <trkpt lat="47.0003" lon="11.0000"><time>2026-06-01T10:00:01Z</time></trkpt>
    </trkseg>
  </trk>
</gpx>`
	data, err := ParseGPX(strings.NewReader(gpxXML), "clockjump.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	if data.ElapsedTimeS < 0 || data.MovingTimeS < 0 {
		t.Fatalf("clock jump produced negative times: elapsed=%d moving=%d", data.ElapsedTimeS, data.MovingTimeS)
	}
}
