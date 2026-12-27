package tools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxPlaceNameRunes bounds activity place names (start_city, start_state,
// start_country) in tool output. The names come from boundary data or an
// optional reverse geocoder, so they are cut short and stripped of line
// breaks and control characters before they reach the model.
const maxPlaceNameRunes = 100

// placeNameColumns are the activity columns sanitized by
// sanitizeActivityPlaceNames: every reverse-geocoded place name an agent
// tool selects. A tool that starts selecting another geocoded column
// (end_city, end_country) must add it here.
var placeNameColumns = []string{"start_city", "start_state", "start_country"}

// sanitizePlaceName collapses line breaks, control characters and
// direction-override characters into single spaces, trims the result and
// truncates it to maxPlaceNameRunes runes.
func sanitizePlaceName(value string) string {
	return cleanName(value, maxPlaceNameRunes)
}

func singleLineName(value string) string {
	return cleanName(value, len(value))
}

func cleanName(value string, limit int) string {
	if value == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(value))
	pendingSpace := false
	runes := 0
	for _, r := range value {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.IsSpace(r) || isDirectionControl(r) {
			pendingSpace = runes > 0
			continue
		}
		if runes >= limit {
			break
		}
		if pendingSpace {
			if runes+1 >= limit {
				break
			}
			b.WriteByte(' ')
			runes++
			pendingSpace = false
		}
		b.WriteRune(r)
		runes++
	}
	return b.String()
}

// isDirectionControl reports the bidirectional embedding, override and
// isolate characters and the line and paragraph separators.
func isDirectionControl(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x061C, r == 0x2028, r == 0x2029, r == 0x200E, r == 0x200F:
		return true
	}
	return false
}

// sanitizeActivityPlaceNames sanitizes the place-name columns of a tool row
// in place. Non-string values are left alone.
func sanitizeActivityPlaceNames(row map[string]any) {
	for _, column := range placeNameColumns {
		if value, ok := row[column].(string); ok {
			row[column] = sanitizePlaceName(value)
		}
	}
}
