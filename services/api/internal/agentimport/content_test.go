package agentimport

import (
	"strings"
	"testing"

	"github.com/muktihari/fit/profile/typedef"
)

func TestDetectFormat(t *testing.T) {
	for content, want := range map[string]string{
		`<?xml version="1.0" encoding="ISO-8859-1"?><gpx/>`:                             "gpx",
		`<g:gpx xmlns:g="http://www.topografix.com/GPX/1/1"/>`:                          "gpx",
		"\xef\xbb\xbf<?xml version=\"1.0\"?>\n<!-- <gpx> -->\n<TrainingCenterDatabase>": "tcx",
		`<!-- xxx.FIT` + strings.Repeat(" ", 60) + `--><gpx/>`:                          "gpx",
		`<kml><gpx/></kml>`: "",
		"<!--" + strings.Repeat(" ", maxProlog) + "--><gpx/>": "",
		`{"gpx": "<gpx>"}`: "",
		"%PDF-1.7\n%...":   "pdf",
		"text %PDF-1.7":    "",
		"\r\n %PDF-1.7\n":  "pdf",
		"":                 "",
	} {
		if got := detectFormat([]byte(content)); got != want {
			t.Errorf("%.60q = %q, want %q", content, got, want)
		}
	}
	if got := detectFormat(fitFile(t, morning, 1, typedef.SportCycling)); got != "fit" {
		t.Errorf("FIT file = %q", got)
	}
}

func TestHoldsTooMuch(t *testing.T) {
	// A definition of an empty point and as many of them as needed.
	fit := func(number byte, points int) []byte {
		body := append([]byte{0x40, 0, 0, number, 0, 0}, make([]byte, points)...)
		size := len(body)
		head := []byte{14, 0x20, 0, 0, byte(size), byte(size >> 8), byte(size >> 16), byte(size >> 24), '.', 'F', 'I', 'T', 0, 0}
		return append(append(head, body...), 0, 0)
	}
	// Points and sessions that begin at the given seconds.
	sessions := func(points int, starts ...byte) []byte {
		content := fit(20, points)
		body := append(content[14:len(content)-2:len(content)-2], 0x41, 0, 0, 18, 0, 2, 5, 1, 0, 2, 4, 0x86)
		for _, start := range starts {
			body = append(body, 0x01, 1, start, 0, 0, 0x40)
		}
		size := len(body)
		head := append(content[:4:4], byte(size), byte(size>>8), byte(size>>16), byte(size>>24))
		return append(append(append(head, content[8:14]...), body...), 0, 0)
	}
	summary := sessions(MaxRecordingPoints, 1, 1)
	summary[len(summary)-7] = byte(typedef.SportMultisport)
	metadata := sessions(MaxRecordingPoints/2+1, 1, 2)
	metadata[17] = byte(typedef.MesgNumDeviceInfo)
	for _, c := range []struct {
		name, format string
		content      []byte
		want         bool
	}{
		{"GPX", "gpx", []byte(strings.Repeat("<trkpt lat='1'></trkpt>", MaxRecordingPoints)), false},
		{"longer GPX", "gpx", []byte(strings.Repeat("<trkpt\nlat='1'></trkpt>", MaxRecordingPoints+1)), true},
		{"longer GPX with a prefix", "gpx", []byte(strings.Repeat("<g:trkpt/>", MaxRecordingPoints+1)), true},
		{"other elements", "gpx", []byte(strings.Repeat("<trkptx/><wpt/>", MaxRecordingPoints+1)), false},
		{"longer TCX", "tcx", []byte(strings.Repeat("<Trackpoint>", MaxRecordingPoints+1)), true},
		{"FIT", "fit", fit(20, MaxRecordingPoints), false},
		{"longer FIT", "fit", fit(20, MaxRecordingPoints+1), true},
		{"other messages", "fit", fit(19, MaxRecordingPoints+1), false},
		{"too many other messages", "fit", fit(19, 10*MaxRecordingPoints+1), true},
		{"sessions one after another", "fit", sessions(MaxRecordingPoints/2, 1, 2, 3), false},
		{"sessions that begin together", "fit", sessions(MaxRecordingPoints/2, 1, 2, 2, 2), true},
		{"summary sharing the first start", "fit", summary, false},
		{"device messages copied to each session", "fit", metadata, true},
		{"too many sessions", "fit", sessions(0, make([]byte, maxFITSessions+1)...), true},
		{"damaged FIT", "fit", []byte("\x0e\x20\x00\x00\xff\x00\x00\x00.FIT\x00\x00\x41"), false},
	} {
		if got := holdsTooMuch(c.format, c.content); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
