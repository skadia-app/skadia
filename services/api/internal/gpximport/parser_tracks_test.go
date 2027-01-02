package gpximport

import (
	"strings"
	"testing"
)

func TestParseGPXTellsOfFurtherTracks(t *testing.T) {
	const (
		track = `<trk><trkseg><trkpt lat="47" lon="11"><time>2026-05-01T08:00:00Z</time></trkpt><trkpt lat="47.001" lon="11"><time>2026-05-01T08:01:00Z</time></trkpt></trkseg></trk>`
		empty = `<trk><name>Empty</name><trkseg></trkseg></trk>`
	)
	for _, c := range []struct {
		name, tracks string
		more         bool
	}{
		{"one track", track, false},
		{"an empty track", track + empty, false},
		{"two tracks", track + empty + track, true},
	} {
		data, err := ParseGPX(strings.NewReader(`<gpx version="1.1">`+c.tracks+`</gpx>`), "ride.gpx")
		if err != nil || data.MoreRecordings != c.more {
			t.Errorf("%s: %+v, %v, want more = %v", c.name, data, err, c.more)
		}
	}
}
