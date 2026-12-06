package tcximport

import (
	"strings"
	"testing"
)

func TestParseTCX_ConsolidatesSameSecondAndPreservesSubSecond(t *testing.T) {
	tcxXML := `<?xml version="1.0" encoding="UTF-8"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2">
  <Activities>
    <Activity Sport="Biking">
      <Id>2026-06-01T10:00:00Z</Id>
      <Lap StartTime="2026-06-01T10:00:00Z">
        <TotalTimeSeconds>2</TotalTimeSeconds>
        <DistanceMeters>25</DistanceMeters>
        <Track>
          <Trackpoint>
            <Time>2026-06-01T10:00:00Z</Time>
            <Position><LatitudeDegrees>47.0000</LatitudeDegrees><LongitudeDegrees>11.0000</LongitudeDegrees></Position>
            <AltitudeMeters>500</AltitudeMeters>
            <DistanceMeters>0</DistanceMeters>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:00Z</Time>
            <HeartRateBpm><Value>145</Value></HeartRateBpm>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:00Z</Time>
            <HeartRateBpm><Value>148</Value></HeartRateBpm>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:00.200Z</Time>
            <Position><LatitudeDegrees>47.00002</LatitudeDegrees><LongitudeDegrees>11.0000</LongitudeDegrees></Position>
            <AltitudeMeters>501</AltitudeMeters>
            <DistanceMeters>2.5</DistanceMeters>
            <HeartRateBpm><Value>146</Value></HeartRateBpm>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:01Z</Time>
            <Position><LatitudeDegrees>0.0</LatitudeDegrees><LongitudeDegrees>0.0</LongitudeDegrees></Position>
            <AltitudeMeters>502</AltitudeMeters>
            <DistanceMeters>12</DistanceMeters>
            <HeartRateBpm><Value>150</Value></HeartRateBpm>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:02Z</Time>
            <Position><LatitudeDegrees>47.0002</LatitudeDegrees><LongitudeDegrees>11.0000</LongitudeDegrees></Position>
            <AltitudeMeters>505</AltitudeMeters>
            <DistanceMeters>25</DistanceMeters>
            <HeartRateBpm><Value>155</Value></HeartRateBpm>
          </Trackpoint>
        </Track>
      </Lap>
    </Activity>
  </Activities>
</TrainingCenterDatabase>`

	data, err := ParseTCX(strings.NewReader(tcxXML), "test.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	// 4 distinct timestamps: t0 (merged GPS + last non-nil HR=148), t0.200 (preserved!), t+1s, t+2s
	if len(data.Streams) != 4 {
		t.Fatalf("streams len = %d, want 4", len(data.Streams))
	}
	if data.Streams[0].Lat == nil || data.Streams[0].HeartRate == nil || *data.Streams[0].HeartRate != 148 {
		t.Fatalf("t0 complementary+conflict merge failed: %+v", data.Streams[0])
	}
	if data.Streams[1].Time.Nanosecond() != 200_000_000 {
		t.Fatalf("sub-second timestamp lost: %v", data.Streams[1].Time)
	}
	// 3 valid track points (t+1s (0,0) spike excluded)
	if len(data.TrackPoints) != 3 {
		t.Fatalf("track points len = %d, want 3", len(data.TrackPoints))
	}
	// Interval 0->0.2s (+0.2s) + 0.2->1.0s (+0.8s) = 1.0s; 1.0->2.0s has nulled (0,0) GPS -> 0s.
	if data.MovingTimeS != 1 {
		t.Fatalf("MovingTimeS = %d, want 1", data.MovingTimeS)
	}
	// Without TPX speed or lap MaximumSpeed, MaxSpeedMS stays 0 rather than
	// inflating from unsmoothed sub-second distance deltas (streams still get derived speed).
	if data.MaxSpeedMS != 0 {
		t.Fatalf("MaxSpeedMS = %.2f, want 0 without device speed", data.MaxSpeedMS)
	}
	if data.Streams[1].SpeedMS == nil || *data.Streams[1].SpeedMS <= 0 {
		t.Fatalf("expected FillMissingDistanceAndSpeed to populate stream speed, got %v", data.Streams[1].SpeedMS)
	}
}

func TestParseTCX_SubSecond5HzMovingTimeAccumulatesFractionalIntervals(t *testing.T) {
	// 11 points at 5 Hz (0.2s steps across 2.0s): per-interval rounding would
	// drop every 0.2s step to 0; float accumulation yields MovingTimeS == 2.
	tcxXML := `<?xml version="1.0" encoding="UTF-8"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2">
  <Activities>
    <Activity Sport="Biking">
      <Id>2026-06-01T11:00:00Z</Id>
      <Lap StartTime="2026-06-01T11:00:00Z">
        <TotalTimeSeconds>2</TotalTimeSeconds>
        <DistanceMeters>20</DistanceMeters>
        <Track>
          <Trackpoint><Time>2026-06-01T11:00:00.000Z</Time><Position><LatitudeDegrees>47.00000</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>0</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:00.200Z</Time><Position><LatitudeDegrees>47.00002</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>2</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:00.400Z</Time><Position><LatitudeDegrees>47.00004</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>4</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:00.600Z</Time><Position><LatitudeDegrees>47.00006</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>6</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:00.800Z</Time><Position><LatitudeDegrees>47.00008</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>8</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:01.000Z</Time><Position><LatitudeDegrees>47.00010</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>10</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:01.200Z</Time><Position><LatitudeDegrees>47.00012</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>12</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:01.400Z</Time><Position><LatitudeDegrees>47.00014</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>14</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:01.600Z</Time><Position><LatitudeDegrees>47.00016</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>16</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:01.800Z</Time><Position><LatitudeDegrees>47.00018</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>18</DistanceMeters></Trackpoint>
          <Trackpoint><Time>2026-06-01T11:00:02.000Z</Time><Position><LatitudeDegrees>47.00020</LatitudeDegrees><LongitudeDegrees>11.00000</LongitudeDegrees></Position><DistanceMeters>20</DistanceMeters></Trackpoint>
        </Track>
      </Lap>
    </Activity>
  </Activities>
</TrainingCenterDatabase>`

	data, err := ParseTCX(strings.NewReader(tcxXML), "5hz.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	if len(data.Streams) != 11 {
		t.Fatalf("streams len = %d, want 11", len(data.Streams))
	}
	if data.MovingTimeS != 2 {
		t.Fatalf("5 Hz MovingTimeS = %d, want 2", data.MovingTimeS)
	}
}
