package geosearch

import (
	"regexp"
	"strings"
	"unicode"
)

// parsedQuery is a search text split into the parts of an address. The local
// map data holds street and place names but no house numbers or postcodes, so
// the search looks up name (and locality) and reports that the text held an
// address part (addressDetected) the local data cannot match.
type parsedQuery struct {
	// name is the street or place name.
	name string
	// housenumber is a house number typed before or after the name.
	housenumber string
	// postcode is a postal code typed with the locality or alone.
	postcode string
	// locality is the place after a comma or a postcode ("Street, Town").
	locality string
}

func (p parsedQuery) addressDetected() bool {
	return p.housenumber != "" || p.postcode != ""
}

// housenumberPattern matches a house number: up to four digits, an optional
// letter, and an optional range or second number ("12", "12a", "3/5",
// "10-12b").
const housenumberPattern = `\d{1,4}\s?[a-zA-Z]?(?:\s?[-/]\s?\d{1,4}[a-zA-Z]?)?`

var (
	housenumberOnly = regexp.MustCompile(`^` + housenumberPattern + `$`)
	// trailingHousenumber: a name followed by a house number, separated by
	// whitespace or an abbreviation dot ("Example Street 4", "Example St.4").
	trailingHousenumber = regexp.MustCompile(`^(.*?[^\s\d])(?:\s+|\.\s*)(` + housenumberPattern + `)$`)
	// leadingHousenumber: a house number before the name ("12 Example Road").
	leadingHousenumber = regexp.MustCompile(`^(\d{1,4}[a-zA-Z]?)\s+(\p{L}.*)$`)
	// postcodeOnly and postcodeLocality: a postcode of four or five digits,
	// alone or before the locality ("12345 Exampletown").
	postcodeOnly     = regexp.MustCompile(`^\d{4,5}$`)
	postcodeLocality = regexp.MustCompile(`^(\d{4,5})\s+(\p{L}.*)$`)
	// postcodeSeparator: a five-digit postcode inside the text, followed by a
	// word, separates name and locality like a comma ("Example Street 4
	// 12345 Exampletown"). Four-digit numbers do not separate without a
	// comma: they are as often house numbers.
	postcodeSeparator = regexp.MustCompile(`^(.*?)\s+(\d{5}\s+\p{L}.*)$`)
	spaces            = regexp.MustCompile(`\s+`)
)

// parseQuery splits a normalised search text (see normalizeOptions) into
// name, house number, postcode and locality. A text without any of these
// parts comes back as its name.
func parseQuery(query string) parsedQuery {
	query = strings.TrimSpace(query)
	var p parsedQuery
	main, rest, hasComma := strings.Cut(query, ",")
	main = strings.TrimSpace(main)
	if hasComma {
		rest = strings.TrimSpace(spaces.ReplaceAllString(strings.ReplaceAll(rest, ",", " "), " "))
		// "Via Example, 3": the part after the comma is the house number.
		// Four or five digits alone are read as a postcode instead.
		if housenumberOnly.MatchString(rest) && !postcodeOnly.MatchString(rest) {
			p.housenumber = rest
			rest = ""
		}
	} else {
		switch {
		case postcodeOnly.MatchString(main):
			// Digits only: a postcode.
			p.postcode = main
			return p
		case postcodeLocality.MatchString(main):
			// "12345 Exampletown": a postcode with its locality. Takes
			// precedence over a leading house number.
			m := postcodeLocality.FindStringSubmatch(main)
			p.postcode, p.locality = m[1], strings.TrimSpace(m[2])
			return p
		}
		if m := postcodeSeparator.FindStringSubmatch(main); m != nil && hasLetter(m[1]) {
			main, rest = strings.TrimSpace(m[1]), m[2]
		}
	}

	if rest != "" {
		if m := postcodeLocality.FindStringSubmatch(rest); m != nil {
			p.postcode, p.locality = m[1], strings.TrimSpace(m[2])
		} else if postcodeOnly.MatchString(rest) {
			p.postcode = rest
		} else {
			p.locality = rest
		}
	}

	if p.housenumber == "" {
		if m := trailingHousenumber.FindStringSubmatch(main); m != nil && hasLetter(m[1]) {
			main, p.housenumber = strings.TrimSpace(m[1]), m[2]
		} else if m := leadingHousenumber.FindStringSubmatch(main); m != nil {
			p.housenumber, main = m[1], strings.TrimSpace(m[2])
		}
	}
	// "Example St." searches the abbreviation as a prefix.
	p.name = strings.TrimSpace(strings.TrimSuffix(main, "."))
	return p
}

func hasLetter(s string) bool {
	return strings.IndexFunc(s, unicode.IsLetter) >= 0
}
