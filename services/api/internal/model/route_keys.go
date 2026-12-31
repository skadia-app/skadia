package model

import "regexp"

// RouteRefPrefix starts every key of a place the assistant found.
const RouteRefPrefix = "route-ref:"

// The keys can stand in JSON, in JSON kept as text inside JSON (every level
// adds backslashes before a quote) and in a text that was cut off anywhere.
var (
	placeKey   = regexp.MustCompile(RouteRefPrefix + `[0-9A-Za-z-]+`)
	previewKey = regexp.MustCompile(`((?:route_)?preview_token\\*"\s*:\s*\\*")[^"\\]*`)
)

// WithoutRouteKeys removes the keys of found places and shown routes from
// stored tool data that leaves the server: tool cards and the data export.
// Everything else stays as it is, and valid JSON stays valid.
func WithoutRouteKeys[T ~string | ~[]byte](data T) T {
	out := placeKey.ReplaceAll([]byte(data), []byte(RouteRefPrefix+"[removed]"))
	return T(previewKey.ReplaceAll(out, []byte("${1}[removed]")))
}
