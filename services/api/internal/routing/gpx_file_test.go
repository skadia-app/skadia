package routing

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/paulmach/orb"
)

// The browser reads the same samples, see frontend/src/lib/gpx/parse.test.ts.
func TestReadGPXFileLikeTheBrowser(t *testing.T) {
	raw, err := os.ReadFile("../../../../frontend/src/lib/gpx/samples.json")
	if os.IsNotExist(err) {
		t.Skip("frontend sources not available")
	}
	if err != nil {
		t.Fatal(err)
	}
	type line struct {
		Kind                string
		Source, Part, Parts int
		Name, Type          string
		Coordinates         orb.LineString
		Heights             []*float64
	}
	var samples []struct {
		Name, XML, Error string
		Lines            []line
	}
	if err := json.Unmarshal(raw, &samples); err != nil || len(samples) < 20 {
		t.Fatalf("%d samples, %v", len(samples), err)
	}
	for _, s := range samples {
		t.Run(s.Name, func(t *testing.T) {
			found, err := ReadGPXFile([]byte(s.XML))
			reason := ""
			if failed, ok := errors.AsType[*GPXFileError](err); ok {
				reason = failed.Reason
			}
			if reason != s.Error || (err != nil) != (s.Error != "") {
				t.Fatalf("%v, want %q", err, s.Error)
			}
			lines := make([]line, 0, len(found))
			for _, l := range found {
				lines = append(lines, line{l.Kind, l.Source, l.Part, l.Parts, l.Name, l.Type, l.Line, l.Heights})
			}
			if s.Error == "" && !reflect.DeepEqual(lines, s.Lines) {
				got, _ := json.Marshal(lines)
				want, _ := json.Marshal(s.Lines)
				t.Errorf("%s, want %s", got, want)
			}
		})
	}
}

func TestReadGPXFileLimits(t *testing.T) {
	gpx := func(body string) string { return `<gpx version="1.1">` + body + `</gpx>` }
	const mark = `<wpt lat="0" lon="0"/>`
	points := func(n int) string {
		return gpx(`<trk><trkseg>` + strings.Repeat(`<trkpt lat="0" lon="1"/>`, n-1) + `<trkpt lat="0" lon="2"/></trkseg></trk>`)
	}
	for _, tt := range []struct{ name, fits, exceeds string }{
		{"bytes", gpx(mark) + strings.Repeat(" ", MaxGPXFileBytes-len(gpx(mark))), gpx(mark) + strings.Repeat(" ", MaxGPXFileBytes-len(gpx(mark))+1)},
		{"points", points(MaxGPXFilePoints), points(MaxGPXFilePoints + 1)},
		{"waypoints", gpx(strings.Repeat(mark, 1000)), gpx(strings.Repeat(mark, 1001))},
		{"parts", gpx(mark + strings.Repeat(`<trk><trkseg/></trk>`, 250)), gpx(mark + strings.Repeat(`<trk><trkseg/></trk>`, 251))},
		{"depth", gpx(mark + strings.Repeat("<x>", 63) + strings.Repeat("</x>", 63)), gpx(mark + strings.Repeat("<x>", 64) + strings.Repeat("</x>", 64))},
	} {
		if _, err := ReadGPXFile([]byte(tt.fits)); err != nil {
			t.Errorf("%s within the limit: %v", tt.name, err)
		}
		_, err := ReadGPXFile([]byte(tt.exceeds))
		if failed, ok := errors.AsType[*GPXFileError](err); !ok || failed.Reason != tt.name {
			t.Errorf("%s beyond the limit: %v", tt.name, err)
		}
	}
	if _, err := ReadGPXFile([]byte{0xff}); err == nil {
		t.Error("bytes that are no UTF-8 accepted")
	}
}

// A line from a file is a valid route, also without heights.
func TestRouteFromGPXFileLine(t *testing.T) {
	lines, err := ReadGPXFile([]byte(`<gpx version="1.1"><trk><trkseg>
		<trkpt lat="46" lon="11"><ele>1000</ele></trkpt><trkpt lat="46.01" lon="11"><ele>1100</ele></trkpt><trkpt lat="46" lon="11"><ele>1050</ele></trkpt></trkseg></trk>
		<trk><trkseg><trkpt lat="46" lon="11"/><trkpt lat="46.01" lon="11"><ele>1100</ele></trkpt><trkpt lat="46.02" lon="11.3"><ele>900</ele></trkpt></trkseg></trk></gpx>`))
	if err != nil || len(lines) != 2 {
		t.Fatalf("%d lines, %v", len(lines), err)
	}
	for i, line := range lines {
		route, err := line.Route()
		if err != nil {
			t.Fatal(err)
		}
		route.Name, route.Profile = "Loop", "hiking"
		path, err := NormalizeGPXRoute(route)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(path.Line, line.Line) || len(path.Profile) != len(line.Line) {
			t.Errorf("line %d: %v with %d heights", i, path.Line, len(path.Profile))
		}
		if i == 0 {
			if *route.TotalElevationGain != 100 || *route.TotalElevationLoss != 50 || math.Abs(*route.TotalDistanceM-2224) > 1 {
				t.Errorf("climb %v, descent %v, length %v", *route.TotalElevationGain, *route.TotalElevationLoss, *route.TotalDistanceM)
			}
			continue
		}
		if route.TotalElevationGain != nil || path.Profile[0].EleM != nil {
			t.Errorf("a missing height became %v with climb %v", path.Profile[0].EleM, route.TotalElevationGain)
		}
	}
}
