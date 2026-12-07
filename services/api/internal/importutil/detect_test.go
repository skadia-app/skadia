package importutil

import "testing"

// syntheticFITHeader returns a minimal 14-byte FIT file header (size,
// protocol, profile, data size, ".FIT", header CRC) followed by a few
// payload bytes.
func syntheticFITHeader() []byte {
	b := []byte{14, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T', 0x12, 0x34}
	return append(b, 0x40, 0x00, 0x00, 0x00)
}

// syntheticFIT12Header returns a 12-byte FIT header without header CRC.
func syntheticFIT12Header() []byte {
	b := []byte{12, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T'}
	return append(b, 0x40, 0x00, 0x00, 0x00)
}

const syntheticGPX = `<?xml version="1.0" encoding="UTF-8"?><gpx version="1.1" creator="test"><trk></trk></gpx>`
const syntheticTCX = `<?xml version="1.0" encoding="UTF-8"?><TrainingCenterDatabase></TrainingCenterDatabase>`
const syntheticManualSidecar = `{"schema_version":1,"file_format":"manual","sport_type":"running","started_at":"2026-01-01T08:00:00Z"}`
const syntheticStravaCSVSidecar = "\ufeff\n  {\"schema_version\":1,\"file_format\":\"strava_csv\",\"sport_type\":\"cycling\"}"

// syntheticFIT16Header returns a FIT header declaring 16 bytes, as a future
// header extension could.
func syntheticFIT16Header() []byte {
	b := []byte{16, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T', 0x12, 0x34, 0x00, 0x00}
	return append(b, 0x40, 0x00, 0x00, 0x00)
}

func TestDetectContentFormat(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"fit 14-byte header", syntheticFITHeader(), "fit"},
		{"fit 12-byte header", syntheticFIT12Header(), "fit"},
		{"fit 16-byte header", syntheticFIT16Header(), "fit"},
		{"fit header size below 12", []byte{11, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T', 0x00}, ""},
		{"fit header size beyond data", []byte{40, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T', 0x00, 0x00}, ""},
		{"manual sidecar", []byte(syntheticManualSidecar), "manual"},
		{"strava_csv sidecar with BOM and whitespace", []byte(syntheticStravaCSVSidecar), "strava_csv"},
		{"truncated sidecar", []byte(syntheticManualSidecar[:30]), ""},
		{"json with other file_format", []byte(`{"file_format":"fit"}`), ""},
		{"json without file_format", []byte(`{"sport_type":"running"}`), ""},
		{"fit signature at wrong offset", []byte{14, 0x10, 0x00, 0x08, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, '.', 'F', 'I', 'T'}, ""},
		{"gpx", []byte(syntheticGPX), "gpx"},
		{"tcx", []byte(syntheticTCX), "tcx"},
		{"empty", nil, ""},
		{"short fit-like", []byte{12, '.', 'F', 'I', 'T'}, ""},
	}
	for _, tc := range cases {
		if got := DetectContentFormat(tc.data); got != tc.want {
			t.Errorf("%s: DetectContentFormat = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDetectFormat_ContentBeatsExtension(t *testing.T) {
	if got := DetectFormat(syntheticFITHeader(), "12345.gpx"); got != "fit" {
		t.Fatalf("FIT bytes named .gpx: got %q, want fit", got)
	}
	if got := DetectFormat([]byte(syntheticGPX), "ride.fit"); got != "gpx" {
		t.Fatalf("GPX bytes named .fit: got %q, want gpx", got)
	}
	if got := DetectFormat([]byte(syntheticManualSidecar), "ride.gpx"); got != "gpx" {
		t.Fatalf("sidecar JSON is not a track file: got %q, want gpx (extension fallback)", got)
	}
	if got := DetectFormat([]byte("no signature"), "ride.tcx"); got != "tcx" {
		t.Fatalf("unknown bytes named .tcx: got %q, want tcx (extension fallback)", got)
	}
}

func TestResolveStoredFileFormat(t *testing.T) {
	cases := []struct {
		name          string
		label         string
		data          []byte
		want          string
		wantCorrected bool
	}{
		{"gpx label on fit bytes", "gpx", syntheticFITHeader(), "fit", true},
		{"tcx label on fit bytes", "tcx", syntheticFITHeader(), "fit", true},
		{"fit label on gpx bytes", "fit", []byte(syntheticGPX), "gpx", true},
		{"gpx label on tcx bytes", "gpx", []byte(syntheticTCX), "tcx", true},
		{"matching label", "fit", syntheticFITHeader(), "fit", false},
		{"unknown content keeps label", "gpx", []byte("garbage"), "gpx", false},
		{"strava_csv label on fit bytes", "strava_csv", syntheticFITHeader(), "fit", true},
		{"manual label on gpx bytes", "manual", []byte(syntheticGPX), "gpx", true},
		{"matching sidecar label", "manual", []byte(syntheticManualSidecar), "manual", false},
		{"fit label on manual sidecar", "fit", []byte(syntheticManualSidecar), "manual", true},
		{"manual label on strava_csv sidecar", "manual", []byte(syntheticStravaCSVSidecar), "strava_csv", true},
		{"empty sidecar keeps label", "strava_csv", nil, "strava_csv", false},
		{"empty label untouched", "", syntheticFITHeader(), "", false},
	}
	for _, tc := range cases {
		got, corrected := ResolveStoredFileFormat(tc.label, tc.data)
		if got != tc.want || corrected != tc.wantCorrected {
			t.Errorf("%s: got (%q, %t), want (%q, %t)", tc.name, got, corrected, tc.want, tc.wantCorrected)
		}
	}
}
