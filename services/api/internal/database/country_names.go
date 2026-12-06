package database

import (
	"strings"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

// countryNameSeparators split multilingual boundary names such as
// "Schweiz/Suisse/Svizzera/Svizra" or "Civitas Vaticana - Città del Vaticano".
var countryNameSeparators = strings.NewReplacer(
	"/", "\x00", ";", "\x00", " - ", "\x00", " – ", "\x00", " — ", "\x00",
)

// CountryNameMatchesCode reports whether name is a name of the country with
// the given ISO 3166-1 alpha-2 code in any language known to the CLDR display
// tables. Multilingual names match when any of their parts matches. It lets
// callers verify that a code from another source belongs to a country name
// found in local boundary data before combining the two.
func CountryNameMatchesCode(name, code string) bool {
	code = normalizeCountryCode(code)
	if code == "" {
		return false
	}
	region, err := language.ParseRegion(code)
	if err != nil {
		return false
	}
	parts := map[string]bool{}
	for part := range strings.SplitSeq(countryNameSeparators.Replace(name), "\x00") {
		if p := strings.ToLower(strings.TrimSpace(part)); p != "" {
			parts[p] = true
		}
	}
	if len(parts) == 0 {
		return false
	}
	for _, tag := range display.Supported.Tags() {
		namer := display.Regions(tag)
		if namer == nil {
			continue
		}
		if n := namer.Name(region); n != "" && parts[strings.ToLower(n)] {
			return true
		}
	}
	return false
}

// SameCountryName reports whether two country names are equal ignoring case
// and surrounding whitespace.
func SameCountryName(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && strings.EqualFold(a, b)
}
