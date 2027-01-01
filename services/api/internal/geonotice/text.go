package geonotice

import (
	"html"
	"net/url"
	"strings"
	"unicode"
)

// Longest stored texts in characters.
const (
	maxNameRunes        = 300
	maxDescriptionRunes = 4000
	maxURLBytes         = 2048
)

// plainText turns a foreign text into plain text of at most limit
// characters: character references are resolved once, control characters and
// those that reverse the direction of writing are dropped. The result can
// look like HTML; it is only ever shown as text.
func plainText(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
			return -1
		}
		return r
	}, html.UnescapeString(s))
	s = strings.TrimSpace(s)
	if runes := []rune(s); len(runes) > limit {
		s = strings.TrimSpace(string(runes[:limit-1])) + "…"
	}
	return s
}

// webURL returns a foreign address when a browser may open it, else "".
func webURL(s string) string {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURLBytes || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.String()
}
