package importutil

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
)

// Stored original formats that are JSON sidecars written by Skadia instead of
// track files. Their JSON carries the same value in "file_format".
const (
	SidecarFormatManual    = "manual"
	SidecarFormatStravaCSV = "strava_csv"
)

// DetectFormat identifies the activity track file format from raw bytes and
// filename. Returns "fit", "gpx", "tcx", or "" if unknown. The content
// decides; the filename extension is only a fallback for content without a
// known signature.
func DetectFormat(data []byte, filename string) string {
	if format := detectTrackContentFormat(data); format != "" {
		return format
	}

	// Fallback: check extension
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".fit":
		return "fit"
	case ".gpx":
		return "gpx"
	case ".tcx":
		return "tcx"
	}

	return ""
}

// DetectContentFormat identifies a stored activity original from its bytes
// only: "fit", "gpx" or "tcx" for track files, "manual" or "strava_csv" for a
// complete JSON sidecar object whose "file_format" names one of those, and ""
// when the content is not recognised. It never consults a filename or label.
// Sidecar detection needs the whole JSON document; a truncated one is "".
func DetectContentFormat(data []byte) string {
	if format := detectTrackContentFormat(data); format != "" {
		return format
	}
	return detectSidecarFormat(data)
}

// detectTrackContentFormat recognises FIT, GPX and TCX content.
func detectTrackContentFormat(data []byte) string {
	// FIT: the first byte is the header length (12 in older files, 14 with a
	// header CRC; larger values are allowed for future headers) and bytes
	// 8..11 carry the ".FIT" data type signature.
	if len(data) >= 12 {
		headerSize := int(data[0])
		if headerSize >= 12 && headerSize <= len(data) && string(data[8:12]) == ".FIT" {
			return "fit"
		}
	}

	// XML-based formats
	content := string(data[:min(len(data), 1024)])
	lower := strings.ToLower(content)

	if strings.Contains(lower, "<gpx") {
		return "gpx"
	}
	if strings.Contains(lower, "<trainingcenterdatabase") {
		return "tcx"
	}
	return ""
}

// trimJSONPrefix drops an optional UTF-8 byte order mark and leading
// whitespace.
func trimJSONPrefix(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	return bytes.TrimLeft(data, " \t\r\n")
}

// detectSidecarFormat recognises a JSON sidecar by its "file_format" value.
func detectSidecarFormat(data []byte) string {
	data = trimJSONPrefix(data)
	if len(data) == 0 || data[0] != '{' {
		return ""
	}
	var probe struct {
		FileFormat string `json:"file_format"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return ""
	}
	switch probe.FileFormat {
	case SidecarFormatManual, SidecarFormatStravaCSV:
		return probe.FileFormat
	}
	return ""
}

// ResolveStoredFileFormat returns the format to parse a stored original file
// with. A non-empty stored label is checked against the file content: when
// DetectContentFormat recognises the bytes as a different format, the content
// wins and corrected is true. Unrecognised content and an empty label keep
// the label.
func ResolveStoredFileFormat(label string, data []byte) (format string, corrected bool) {
	if label == "" {
		return label, false
	}
	detected := DetectContentFormat(data)
	if detected == "" || detected == label {
		return label, false
	}
	return detected, true
}
