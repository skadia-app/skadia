package model

import (
	"fmt"
	"net"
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
	TileTemplateMultipleSecrets        = "multiple_secrets"
	TileTemplateAddressMissing         = "tile_address_missing"
	TileTemplateAddressAmbiguous       = "tile_address_ambiguous"
	TileTemplateSizeWithoutBBox        = "size_without_bbox"
	TileTemplatePlaceholderInHost      = "placeholder_in_host"
	TileTemplateCredentials            = "credentials_in_url"
	TileTemplateUnsupportedProjection  = "unsupported_projection"
	TileTemplateInvalidTime            = "invalid_time_placeholder"
)

const (
	// tileTemplateMaxLen counts characters, like the DB CHECK.
	tileTemplateMaxLen = 2048
	// tileTemplateMaxServers bounds {switch:a,b,...}: every server name is
	// looked up when an address is saved.
	tileTemplateMaxServers = 20
	bboxPlaceholder        = "{bbox-epsg-3857}"
	timePlaceholder        = "{time}"
)

// TileCoordinate names a tile by zoom, column and row, counted from the
// north-west corner.
type TileCoordinate struct{ Z, X, Y int }

// tilePlaceholders gives the value of every placeholder besides {switch:...}
// for a tile and the edge length of its image. PLACEHOLDER_VALUES in
// frontend/src/lib/tileTemplate.ts is the same table.
var tilePlaceholders = map[string]func(tile TileCoordinate, tileSize int) string{
	"{z}":           func(tile TileCoordinate, _ int) string { return strconv.Itoa(tile.Z) },
	"{x}":           func(tile TileCoordinate, _ int) string { return strconv.Itoa(tile.X) },
	"{y}":           func(tile TileCoordinate, _ int) string { return strconv.Itoa(tile.Y) },
	"{-y}":          func(tile TileCoordinate, _ int) string { return strconv.Itoa(tile.rowFromBottom()) },
	"{quadkey}":     func(tile TileCoordinate, _ int) string { return tile.quadkey() },
	bboxPlaceholder: func(tile TileCoordinate, _ int) string { return tile.extent() },
	"{width}":       func(_ TileCoordinate, tileSize int) string { return strconv.Itoa(tileSize) },
	"{height}":      func(_ TileCoordinate, tileSize int) string { return strconv.Itoa(tileSize) },
	// Standard resolution.
	"{ratio}": func(TileCoordinate, int) string { return "" },
	// The parameter is dropped before an address is filled.
	timePlaceholder: func(TileCoordinate, int) string { return "" },
}

func (t TileCoordinate) rowFromBottom() int { return 1<<t.Z - 1 - t.Y }

func (t TileCoordinate) quadkey() string {
	key := make([]byte, t.Z)
	for i := range key {
		level := t.Z - 1 - i
		key[i] = '0' + byte(t.X>>level&1) + 2*byte(t.Y>>level&1)
	}
	return string(key)
}

// halfMercatorWorld is half the circumference of the Web Mercator world in metres.
const halfMercatorWorld = 20037508.342789244

// extent returns west, south, east and north of the tile in EPSG:3857.
func (t TileCoordinate) extent() string {
	size := 2 * halfMercatorWorld / float64(int(1)<<t.Z)
	row := t.rowFromBottom()
	sides := make([]string, 4)
	for i, steps := range []int{t.X, row, t.X + 1, row + 1} {
		// The conversion keeps the two steps apart, so that every processor and
		// the web interface round alike.
		sides[i] = strconv.FormatFloat(float64(float64(steps)*size)-halfMercatorWorld, 'f', -1, 64)
	}
	return strings.Join(sides, ",")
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

// TileServer is a server a url_template can load from. Host is a lower-case
// name or an IP address, as browsers read it.
type TileServer struct {
	Scheme string // "https" or "http"
	Host   string
	Port   uint16
}

func (s TileServer) String() string {
	return s.Scheme + "://" + net.JoinHostPort(s.Host, strconv.Itoa(int(s.Port)))
}

// tileTemplateServers checks the form of a new or changed url_template and
// returns every server it can load from. The servers themselves are not
// checked. plainHTTP accepts http addresses, which only the Skadia server can
// load.
func tileTemplateServers(tpl string, plainHTTP bool) ([]TileServer, error) {
	tpl = strings.TrimSpace(tpl)
	names, seen, err := checkTileTemplate(tpl, plainHTTP)
	if err != nil {
		return nil, err
	}
	var servers []TileServer
	for _, name := range names {
		u, server, err := parseTileAddress(fillTileTemplate(tpl, name, TileCoordinate{Z: 1}, 256, "key"))
		if err != nil {
			return nil, fmt.Errorf("url_template: %w", err)
		}
		if seen[bboxPlaceholder] {
			if err := checkMapProjection(u); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(servers, server) {
			servers = append(servers, server)
		}
	}
	return servers, nil
}

// checkTileTemplate applies the rules that do not need a filled address. It
// returns the servers of the {switch:...} (one empty entry without one) and the
// other placeholders sent to the server.
func checkTileTemplate(tpl string, plainHTTP bool) (names []string, seen map[string]bool, err error) {
	if utf8.RuneCountInString(tpl) > tileTemplateMaxLen {
		return nil, nil, &TileTemplateError{TileTemplateTooLong, fmt.Sprintf("too long (max %d)", tileTemplateMaxLen)}
	}
	names, _, err = scanTilePlaceholders(tpl)
	if err != nil {
		return nil, nil, err
	}
	_, seen, err = scanTilePlaceholders(tileAddressingPart(tpl))
	if err != nil {
		return nil, nil, err
	}
	if err := checkTileAddressing(seen); err != nil {
		return nil, nil, err
	}
	if err := checkTimeParameter(tpl, seen); err != nil {
		return nil, nil, err
	}
	if !reWebScheme.MatchString(tpl) {
		return nil, nil, fmt.Errorf("url_template: %w", errAddressStart)
	}
	authority := urlAuthority(tpl)
	for _, m := range reTilePlaceholder.FindAllString(authority, -1) {
		if !strings.HasPrefix(m, "{switch:") {
			return nil, nil, &TileTemplateError{TileTemplatePlaceholderInHost, "only {switch:a,b,...} is allowed in the host name"}
		}
	}
	if strings.Contains(authority, "@") {
		return nil, nil, errTileTemplateCredentials()
	}
	if !plainHTTP && strings.HasPrefix(strings.ToLower(tpl), "http:") {
		return nil, nil, fmt.Errorf("url_template: %w", ErrHTTPSRequired)
	}
	if !validAddressCharacters(tpl) {
		return nil, nil, fmt.Errorf("url_template: %w", errAddressInvalid)
	}
	return names, seen, nil
}

// TileURL returns the address of one tile and the server it leads to.
// Neighbouring tiles are spread over the servers of a {switch:...} the way the
// web interface does it. The address has the form tileTemplateServers accepts,
// also with plain http, and is escaped like browsers do it. secret takes the
// place of {secret}.
func TileURL(tpl string, tile TileCoordinate, tileSize int, secret string) (*url.URL, TileServer, error) {
	tpl = strings.TrimSpace(tpl)
	names, _, err := checkTileTemplate(tpl, true)
	if err != nil {
		return nil, TileServer{}, err
	}
	u, server, err := parseTileAddress(fillTileTemplate(tpl, names[(tile.X+tile.Y)%len(names)], tile, tileSize, secret))
	if err != nil {
		return nil, TileServer{}, err
	}
	// The server that was checked, not another way to write its name.
	u.Host = net.JoinHostPort(server.Host, strconv.Itoa(int(server.Port)))
	if u.Port() == defaultPorts[u.Scheme] {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	u.Fragment, u.RawFragment = "", ""
	return u, server, nil
}

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// parseTileAddress parses an address without placeholders.
func parseTileAddress(address string) (*url.URL, TileServer, error) {
	authority := urlAuthority(address)
	pathStart := strings.Index(address, "://") + len("://") + len(authority)
	u, err := url.Parse(address[:pathStart] + escapeLikeBrowser(address[pathStart:]))
	if err != nil {
		return nil, TileServer{}, errAddressInvalid
	}
	if u.Hostname() == "" || !validAuthority(authority) {
		return nil, TileServer{}, ErrInvalidHost
	}
	name, ip, err := browserHost(u.Hostname())
	if err != nil {
		return nil, TileServer{}, err
	}
	if ip != nil {
		name = ip.String()
	}
	port := u.Port()
	if port == "" {
		port = defaultPorts[u.Scheme]
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return nil, TileServer{}, errAddressInvalid
	}
	return u, TileServer{Scheme: u.Scheme, Host: name, Port: uint16(number)}, nil
}

// escapeLikeBrowser escapes the characters in path and query that browsers
// escape too when they send the address (WHATWG URL). What is escaped already
// stays as it is.
func escapeLikeBrowser(address string) string {
	var escaped strings.Builder
	inQuery := false
	for i := range len(address) {
		c := address[i]
		inQuery = inQuery || c == '?'
		special := "\"<>`^|{}"
		if inQuery {
			special = "\"<>'"
		}
		if c <= ' ' || c >= 0x7f || strings.IndexByte(special, c) >= 0 {
			fmt.Fprintf(&escaped, "%%%02X", c)
		} else {
			escaped.WriteByte(c)
		}
	}
	return escaped.String()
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
			if _, ok := tilePlaceholders[m]; !ok && m != secretPlaceholder {
				return nil, nil, &TileTemplateError{TileTemplateUnsupportedPlaceholder, "contains an unsupported placeholder"}
			}
			// A long key in many places would make a huge address.
			if m == secretPlaceholder && seen[m] {
				return nil, nil, &TileTemplateError{TileTemplateMultipleSecrets, "{secret} may occur only once"}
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

// splitQuery splits an address before the "?", in the parts of its query and
// before the "#". There are no parts without a query.
func splitQuery(address string) (start string, parts []string, fragment string) {
	if at := strings.IndexByte(address, '#'); at >= 0 {
		address, fragment = address[:at], address[at:]
	}
	start, query, found := strings.Cut(address, "?")
	if found {
		parts = strings.Split(query, "&")
	}
	return start, parts, fragment
}

func isTimeParameter(part string) bool {
	name, value, _ := strings.Cut(part, "=")
	return strings.EqualFold(name, "time") && value == timePlaceholder
}

// usesTime reports whether the web interface can choose the time an address
// shows.
func usesTime(tpl string) bool {
	return strings.Contains(tpl, timePlaceholder)
}

// checkTimeParameter accepts {time} only as the whole parameter TIME={time} of a
// map service address, and only once, so that the parameter can be left out.
func checkTimeParameter(tpl string, seen map[string]bool) error {
	if !usesTime(tpl) {
		return nil
	}
	_, parts, _ := splitQuery(tpl)
	named := 0
	for _, part := range parts {
		if name, _, _ := strings.Cut(part, "="); strings.EqualFold(name, "time") {
			named++
		}
	}
	if seen[bboxPlaceholder] && named == 1 && strings.Count(tpl, timePlaceholder) == 1 && slices.ContainsFunc(parts, isTimeParameter) {
		return nil
	}
	return &TileTemplateError{TileTemplateInvalidTime, "{time} may occur only once, as TIME={time} next to " + bboxPlaceholder}
}

// withoutTime leaves out the parameter TIME={time}. A map service then shows its
// current state.
func withoutTime(tpl string) string {
	if !usesTime(tpl) {
		return tpl
	}
	start, parts, fragment := splitQuery(tpl)
	return start + "?" + strings.Join(slices.DeleteFunc(parts, isTimeParameter), "&") + fragment
}

func fillTileTemplate(tpl, server string, tile TileCoordinate, tileSize int, secret string) string {
	tpl = withoutTime(tpl)
	return reTilePlaceholder.ReplaceAllStringFunc(tpl, func(m string) string {
		if m == secretPlaceholder {
			return escapeSecret(secret)
		}
		if value, ok := tilePlaceholders[m]; ok {
			return value(tile, tileSize)
		}
		return server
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
