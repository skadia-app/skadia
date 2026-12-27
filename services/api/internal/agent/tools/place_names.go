package tools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxPlaceNameRunes bounds activity place names in tool output.
// The names come from boundary data or an optional reverse geocoder.
// Strip line breaks and control characters before they reach the model.
const maxPlaceNameRunes = 100

// placeNameColumns are the activity columns sanitized by
// sanitizeActivityPlaceNames: every reverse-geocoded place name an agent
// tool selects, including country codes.
var placeNameColumns = []string{"start_city", "start_state", "start_country", "start_country_code", "end_city", "end_country", "end_country_code"}

// A known destination is useful even if the start is unknown. Only the
// detail needs to distinguish a loop from a missing destination.
func compactDestination(dst, row map[string]any) {
	if end := stringValue(row["end_city"]); end != "" && end != stringValue(row["start_city"]) {
		dst["end_city"] = end
	} else {
		delete(dst, "end_city")
	}
}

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
	for i, r := range value {
		if invisibleNameRune(r) {
			continue
		}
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
		if r == '\U0001f3f4' {
			// Copy a complete subdivision flag suffix as a unit. The loop
			// skips the individual tags on subsequent iterations.
			tags := flagTags(value[i+utf8.RuneLen(r):])
			n := utf8.RuneCountInString(tags)
			if runes+n > limit {
				break
			}
			b.WriteString(tags)
			runes += n
		}
	}
	return b.String()
}

// Drop invisible spacing and standalone tags without splitting a word.
// Keep ZWNJ and ZWJ: they can change the spelling of a name.
func invisibleNameRune(r rune) bool {
	return r == '\u200b' || r == '\u2060' || r == '\ufeff' || r == '\U000e0001' || (r >= '\U000e0020' && r <= '\U000e007f')
}

func flagTags(s string) string {
	for i, r := range s {
		if i > 0 && r == '\U000e007f' {
			return s[:i+utf8.RuneLen(r)]
		}
		if r < '\U000e0020' || r > '\U000e007e' {
			break
		}
	}
	return ""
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
