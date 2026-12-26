package tcximport

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestParseTCX_DistanceLimits(t *testing.T) {
	point := func(second int, distance float64) string {
		return fmt.Sprintf(`<Trackpoint><Time>2026-01-01T00:00:%02dZ</Time><DistanceMeters>%g</DistanceMeters></Trackpoint>`, second, distance)
	}
	track := func(points string) string {
		return "<Lap><Track>" + points + "</Track></Lap>"
	}
	const half = "<Lap><DistanceMeters>500000000</DistanceMeters></Lap>"
	doc := func(laps string) *strings.Reader {
		return strings.NewReader(`<TrainingCenterDatabase><Activities><Activity Sport="Biking">` + laps + `</Activity></Activities></TrainingCenterDatabase>`)
	}
	t.Run("inclusive limit after reset", func(t *testing.T) {
		points := point(0, 0) + point(1, 500_000_000) + point(2, 0) + point(3, 500_000_000)
		data, err := ParseTCX(doc(half+half+track(points)), "synthetic.tcx")
		if err != nil {
			t.Fatal(err)
		}
		if data.DistanceM != 1_000_000_000 || len(data.Streams) != 4 || data.Streams[3].DistanceM == nil || *data.Streams[3].DistanceM != data.DistanceM {
			t.Fatal("expected both lap total and corrected stream to reach the inclusive limit")
		}
	})
	for _, tt := range []struct {
		name string
		laps string
	}{
		{"negative lap", half + "<Lap><DistanceMeters>-1</DistanceMeters></Lap>"},
		{"lap sum", half + half + "<Lap><DistanceMeters>1</DistanceMeters></Lap>"},
		{"negative point", track(point(0, -1) + point(1, 10))},
		{"overwritten point", track(point(0, 1_000_000_001) + point(0, 10))},
		{"reset", track(point(0, 600_000_000) + point(1, 0) + point(2, 500_000_000))},
		{"GPS gap", track(`
			<Trackpoint><Time>2026-01-01T00:00:00Z</Time><Position><LatitudeDegrees>1</LatitudeDegrees><LongitudeDegrees>10</LongitudeDegrees></Position><DistanceMeters>999999999</DistanceMeters></Trackpoint>
			<Trackpoint><Time>2026-01-01T00:00:01Z</Time><Position><LatitudeDegrees>1</LatitudeDegrees><LongitudeDegrees>10.01</LongitudeDegrees></Position></Trackpoint>`)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data, err := ParseTCX(doc(tt.laps), "synthetic.tcx")
			if data != nil || err == nil || !strings.Contains(err.Error(), "distance") {
				t.Fatalf("want distance error without activity, got %v", err)
			}
		})
	}
}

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
