package tcximport

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// TestParseTCX_NonFiniteValuesAreAbsent: "NaN" and "Infinity" parse as
// floats; the parser drops them from the stream and the lap totals so no
// parsed total becomes non-finite.
func TestParseTCX_NonFiniteValuesAreAbsent(t *testing.T) {
	tcxData := `<?xml version="1.0"?>
<TrainingCenterDatabase xmlns="http://www.garmin.com/xmlschemas/TrainingCenterDatabase/v2"
  xmlns:ns3="http://www.garmin.com/xmlschemas/ActivityExtension/v2">
  <Activities>
    <Activity Sport="Running">
      <Id>2026-06-01T10:00:00Z</Id>
      <Lap StartTime="2026-06-01T10:00:00Z">
        <TotalTimeSeconds>Infinity</TotalTimeSeconds>
        <DistanceMeters>NaN</DistanceMeters>
        <MaximumSpeed>Infinity</MaximumSpeed>
        <Track>
          <Trackpoint>
            <Time>2026-06-01T10:00:00Z</Time>
            <Position><LatitudeDegrees>-51.3000</LatitudeDegrees><LongitudeDegrees>-141.7000</LongitudeDegrees></Position>
            <AltitudeMeters>Infinity</AltitudeMeters>
            <DistanceMeters>0</DistanceMeters>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:10Z</Time>
            <Position><LatitudeDegrees>-51.3001</LatitudeDegrees><LongitudeDegrees>-141.7000</LongitudeDegrees></Position>
            <AltitudeMeters>NaN</AltitudeMeters>
            <DistanceMeters>Infinity</DistanceMeters>
            <Extensions><ns3:TPX><ns3:Speed>NaN</ns3:Speed></ns3:TPX></Extensions>
          </Trackpoint>
          <Trackpoint>
            <Time>2026-06-01T10:00:20Z</Time>
            <Position><LatitudeDegrees>-51.3002</LatitudeDegrees><LongitudeDegrees>-141.7000</LongitudeDegrees></Position>
            <AltitudeMeters>201.0</AltitudeMeters>
            <DistanceMeters>22.0</DistanceMeters>
          </Trackpoint>
        </Track>
      </Lap>
    </Activity>
  </Activities>
</TrainingCenterDatabase>`
	data, err := ParseTCX(strings.NewReader(tcxData), "synthetic.tcx")
	if err != nil {
		t.Fatalf("ParseTCX: %v", err)
	}
	bad := func(p *float64) bool { return p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0)) }
	for i, p := range data.Streams {
		if bad(p.AltitudeM) || bad(p.SpeedMS) || bad(p.DistanceM) {
			t.Fatalf("stream[%d] holds a non-finite value: alt %v speed %v dist %v", i, p.AltitudeM, p.SpeedMS, p.DistanceM)
		}
	}
	if _, err := json.Marshal(data); err != nil {
		t.Fatalf("parsed activity is not JSON-serialisable: %v", err)
	}
}
