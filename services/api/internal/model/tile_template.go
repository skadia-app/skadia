package model

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// TileTemplateError reports a url_template that does not have the form new
// addresses need. Code is stable: the API returns it and the web interface
// explains it.
type TileTemplateError struct {
	Code   string
	Detail string
}

// Error never repeats a part of the address, which may contain a password or key.
func (e *TileTemplateError) Error() string { return "url_template: " + e.Detail }

// Codes of TileTemplateError. frontend/src/lib/tileTemplate.ts applies the same
// rules with the same codes; testdata/tile_templates.json is read by the tests
// of both.
const (
	TileTemplateTooLong                = "url_template_too_long"
	TileTemplateUnsupportedPlaceholder = "unsupported_placeholder"
	TileTemplateInvalidSwitch          = "invalid_switch"
	TileTemplateMultipleSwitches       = "multiple_switches"
	TileTemplateAddressMissing         = "tile_address_missing"
	TileTemplateAddressAmbiguous       = "tile_address_ambiguous"
	TileTemplateSizeWithoutBBox        = "size_without_bbox"
	TileTemplatePlaceholderInHost      = "placeholder_in_host"
	TileTemplateCredentials            = "credentials_in_url"
	TileTemplateUnsupportedProjection  = "unsupported_projection"
)

const (
	// tileTemplateMaxLen counts characters, like the DB CHECK.
	tileTemplateMaxLen = 2048
	// tileTemplateMaxServers bounds {switch:a,b,...}: every server name is
	// looked up when an address is saved.
	tileTemplateMaxServers = 20
	bboxPlaceholder        = "{bbox-epsg-3857}"
)

// tilePlaceholderSamples lists the placeholders besides {switch:...}, each with
// a value that makes the address parseable.
var tilePlaceholderSamples = map[string]string{
	"{z}":           "1",
	"{x}":           "1",
	"{y}":           "1",
	"{-y}":          "1",
	"{quadkey}":     "1",
	bboxPlaceholder: "0,0,1,1",
	"{width}":       "256",
	"{height}":      "256",
	"{ratio}":       "",
}

var (
	reTilePlaceholder = regexp.MustCompile(`\{[^}]*\}`)
	// The scheme must be written out before any placeholder: urlAuthority finds
	// the host by it.
	reWebScheme = regexp.MustCompile(`(?i)^https?://[^/]`)
	// The host name and port of a filled address. Browsers reject the excluded
	// characters in a host name.
	reWebAuthority = regexp.MustCompile(`^(?:\[[0-9a-fA-F:.]+\]|[^\s\[\]:%<>^|"\x60]+)(?::([0-9]*))?$`)
	reEscape       = regexp.MustCompile(`%[0-9a-fA-F]{2}`)
	// Web Mercator under its current code and the ones it had before, also as
	// URN or address of the code.
	reWebMercator = regexp.MustCompile(`(?i)^(?:EPSG:|ESRI:|urn:ogc:def:crs:EPSG:[^:]*:|https?://www\.opengis\.net/def/crs/EPSG/[^/]+/)?(?:3857|900913|102100|102113)$`)
	// Parameters that name the projection: WMS and image export services.
	reProjectionParam = regexp.MustCompile(`(?i)^(?:crs|srs|bboxsr|imagesr)$`)
)

// tileTemplateHosts checks the form of a new or changed url_template and
// returns the host of every server it can load from. The hosts themselves are
// not checked.
func tileTemplateHosts(tpl string, requireHTTPS bool) ([]string, error) {
	tpl = strings.TrimSpace(tpl)
	if utf8.RuneCountInString(tpl) > tileTemplateMaxLen {
		return nil, &TileTemplateError{TileTemplateTooLong, fmt.Sprintf("too long (max %d)", tileTemplateMaxLen)}
	}
	servers, _, err := scanTilePlaceholders(tpl)
	if err != nil {
		return nil, err
	}
	_, addressing, err := scanTilePlaceholders(tileAddressingPart(tpl))
	if err != nil {
		return nil, err
	}
	if err := checkTileAddressing(addressing); err != nil {
		return nil, err
	}
	if !reWebScheme.MatchString(tpl) {
		return nil, fmt.Errorf("url_template: %w", errAddressStart)
	}
	authority := urlAuthority(tpl)
	for _, m := range reTilePlaceholder.FindAllString(authority, -1) {
		if !strings.HasPrefix(m, "{switch:") {
			return nil, &TileTemplateError{TileTemplatePlaceholderInHost, "only {switch:a,b,...} is allowed in the host name"}
		}
	}
	if strings.Contains(authority, "@") {
		return nil, errTileTemplateCredentials()
	}
	if requireHTTPS && strings.HasPrefix(strings.ToLower(tpl), "http:") {
		return nil, fmt.Errorf("url_template: %w", ErrHTTPSRequired)
	}
	if !validAddressCharacters(tpl) {
		return nil, fmt.Errorf("url_template: %w", errAddressInvalid)
	}

	var hosts []string
	for _, server := range servers {
		address := fillTileTemplateSample(tpl, server)
		u, err := parseLayerURL(address, requireHTTPS)
		if err != nil {
			return nil, fmt.Errorf("url_template: %w", err)
		}
		if !validAuthority(urlAuthority(address)) {
			return nil, fmt.Errorf("url_template: %w", ErrInvalidHost)
		}
		if _, _, err := browserHost(u.Hostname()); err != nil {
			return nil, fmt.Errorf("url_template: %w", err)
		}
		if addressing[bboxPlaceholder] {
			if err := checkMapProjection(u); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(hosts, u.Hostname()) {
			hosts = append(hosts, u.Hostname())
		}
	}
	return hosts, nil
}

func errTileTemplateCredentials() error {
	return &TileTemplateError{TileTemplateCredentials, "must not contain a user name or password"}
}

// scanTilePlaceholders returns the servers of the {switch:...} (one empty
// entry without one) and the other placeholders that occur.
func scanTilePlaceholders(tpl string) (servers []string, seen map[string]bool, err error) {
	seen = map[string]bool{}
	for _, m := range reTilePlaceholder.FindAllString(tpl, -1) {
		if !strings.HasPrefix(m, "{switch:") {
			if _, ok := tilePlaceholderSamples[m]; !ok {
				return nil, nil, &TileTemplateError{TileTemplateUnsupportedPlaceholder, "contains an unsupported placeholder"}
			}
			seen[m] = true
			continue
		}
		if servers != nil {
			return nil, nil, &TileTemplateError{TileTemplateMultipleSwitches, "{switch:a,b,...} may occur only once"}
		}
		list := reSwitch.FindStringSubmatch(m)
		if list == nil || list[0] != m {
			return nil, nil, &TileTemplateError{TileTemplateInvalidSwitch, "contains an invalid {switch:a,b,...}"}
		}
		servers = strings.Split(list[1], ",")
		if len(servers) > tileTemplateMaxServers {
			return nil, nil, &TileTemplateError{TileTemplateInvalidSwitch,
				fmt.Sprintf("{switch:a,b,...} may list at most %d servers", tileTemplateMaxServers)}
		}
	}
	if strings.ContainsAny(reTilePlaceholder.ReplaceAllString(tpl, ""), "{}") {
		return nil, nil, &TileTemplateError{TileTemplateUnsupportedPlaceholder, "unpaired curly bracket"}
	}
	if servers == nil {
		servers = []string{""}
	}
	return servers, seen, nil
}

// checkTileAddressing requires exactly one way to name a tile: zoom, column
// and row, a quadkey, or the map extent.
func checkTileAddressing(seen map[string]bool) error {
	row, rowFromBottom := seen["{y}"], seen["{-y}"]
	grid := seen["{z}"] || seen["{x}"] || row || rowFromBottom
	ways := 0
	for _, used := range []bool{grid, seen["{quadkey}"], seen[bboxPlaceholder]} {
		if used {
			ways++
		}
	}
	switch {
	case ways > 1 || (row && rowFromBottom):
		return &TileTemplateError{TileTemplateAddressAmbiguous,
			"must name a tile in one way only: {z}/{x}/{y}, {z}/{x}/{-y}, {quadkey} or " + bboxPlaceholder}
	case ways == 0 || (grid && (!seen["{z}"] || !seen["{x}"] || (!row && !rowFromBottom))):
		return &TileTemplateError{TileTemplateAddressMissing,
			"must contain {z}, {x} and {y} (or {-y}), {quadkey} or " + bboxPlaceholder}
	case (seen["{width}"] || seen["{height}"]) && !seen[bboxPlaceholder]:
		return &TileTemplateError{TileTemplateSizeWithoutBBox, "{width} and {height} need " + bboxPlaceholder}
	}
	return nil
}

// tileAddressingPart is the path and query sent to the server, not the fragment.
func tileAddressingPart(address string) string {
	address, _, _ = strings.Cut(address, "#")
	if _, rest, ok := strings.Cut(address, "://"); ok {
		if start := strings.IndexAny(rest, "/?"); start >= 0 {
			return rest[start:]
		}
		return ""
	}
	return address
}

// urlAuthority returns the part of an absolute address between "://" and the
// path as written, with user name, password and port.
func urlAuthority(address string) string {
	_, rest, ok := strings.Cut(address, "://")
	if !ok {
		return ""
	}
	if end := strings.IndexAny(rest, `/\?#`); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// validAddressCharacters rejects what browsers and url.Parse read differently:
// a backslash, control characters and a percent sign that escapes nothing.
func validAddressCharacters(address string) bool {
	return !strings.ContainsFunc(address, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f }) &&
		!strings.Contains(reEscape.ReplaceAllString(address, ""), "%")
}

// validAuthority checks host name and port as written in a filled address.
func validAuthority(authority string) bool {
	m := reWebAuthority.FindStringSubmatch(authority)
	if m == nil {
		return false
	}
	if m[1] == "" {
		return true
	}
	_, err := strconv.ParseUint(m[1], 10, 16)
	return err == nil
}

func fillTileTemplateSample(tpl, server string) string {
	return reTilePlaceholder.ReplaceAllStringFunc(tpl, func(m string) string {
		if strings.HasPrefix(m, "{switch:") {
			return server
		}
		return tilePlaceholderSamples[m]
	})
}

// checkMapProjection rejects a map service address (WMS) that asks for another
// projection than the map uses. The parameter names are not case-sensitive.
func checkMapProjection(u *url.URL) error {
	for pair := range strings.SplitSeq(u.RawQuery, "&") {
		name, value, _ := strings.Cut(pair, "=")
		if decoded, err := url.QueryUnescape(name); err != nil || !reProjectionParam.MatchString(decoded) {
			continue
		}
		if decoded, err := url.QueryUnescape(value); err != nil || !reWebMercator.MatchString(decoded) {
			return &TileTemplateError{TileTemplateUnsupportedProjection, "must ask for the projection EPSG:3857"}
		}
	}
	return nil
}
