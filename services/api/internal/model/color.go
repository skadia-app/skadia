package model

import "strings"

// Default colors for user-chosen colors, used when a value is empty (and by
// the data import when a value is not a hex color).
const (
	DefaultTagColor         = "#6366F1"
	DefaultTagTextColor     = "#FFFFFF"
	DefaultPrivacyZoneColor = "#F97316"
	DefaultCustomMapColor   = "#F97316"
)

// HexColorRule describes the accepted color format for error messages.
const HexColorRule = "a hex color #RGB or #RRGGBB"

// NormalizeHexColor reports whether s (surrounding whitespace ignored) is a
// hex color "#RGB" or "#RRGGBB" and returns it in the "#RRGGBB" form; letter
// case is kept. Every user-chosen color (tags, privacy zones, custom maps and
// their markers) is stored in this form, so the web interface can place it
// in style values and append an alpha suffix to it.
func NormalizeHexColor(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) != 4 && len(s) != 7 || s[0] != '#' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		if !isHexDigit(s[i]) {
			return "", false
		}
	}
	if len(s) == 4 {
		return string([]byte{'#', s[1], s[1], s[2], s[2], s[3], s[3]}), true
	}
	return s, true
}

func isHexDigit(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
