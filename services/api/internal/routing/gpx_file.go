package routing

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The reader of planned routes in GPX files. The browser has one of its own in
// frontend/src/lib/gpx, which shows a file before it is saved. Both read the
// samples in samples.json there alike.

// Limits of a GPX file with routes, the same as in the browser.
const (
	MaxGPXFileBytes     = 16 << 20
	MaxGPXFilePoints    = 50_000
	maxGPXFileWaypoints = 1_000
	maxGPXFileParts     = 500
	maxGPXFileDepth     = 64
)

// GPXFileError tells why a GPX file has no routes that can be read. Reason is the
// name the browser gives it.
type GPXFileError struct{ Reason string }

func (e *GPXFileError) Error() string { return "GPX file cannot be read: " + e.Reason }

func unreadableGPX(reason string) error { return &GPXFileError{reason} }

// GPXFileLine is a line that one route can be made of: a track or route of the
// file, or a part of it if it is interrupted.
type GPXFileLine struct {
	Kind   string // "trk" or "rte"
	Source int    // the number of the track or route in the file, from 1
	Part   int    // from 1 to Parts
	Parts  int
	Name   string
	Type   string
	Line   orb.LineString
	// Heights has one entry for each point, nil where the file names none.
	Heights []*float64
}

// Length returns how long the line is in metres.
func (l GPXFileLine) Length() (length float64) {
	for i := 1; i < len(l.Line); i++ {
		length += plannerDistance(l.Line[i-1], l.Line[i])
	}
	return length
}

// Route returns the line as a planned route with its heights. The caller adds
// the other details and calls NormalizeGPXRoute.
func (l GPXFileLine) Route() (*model.PlannedRoute, error) {
	n := len(l.Line)
	profile, coordinates := make([]ElevationPoint, n), make([][]float64, n)
	for i, p := range l.Line {
		coordinates[i], profile[i].EleM = []float64{p[0], p[1]}, l.Heights[i]
		if i > 0 {
			profile[i].DistM = profile[i-1].DistM + plannerDistance(l.Line[i-1], p)
		}
	}
	raw, err := json.Marshal(profile)
	if err != nil {
		return nil, err
	}
	geometry, err := LineJSON(l.Line)
	if err != nil {
		return nil, err
	}
	length := profile[n-1].DistM
	waypoint := func(kind string, p orb.Point) model.RouteWaypoint {
		return model.RouteWaypoint{ID: uuid.NewString(), Type: kind, LatLng: [2]float64{p[1], p[0]}}
	}
	from, to := waypoint("start", l.Line[0]), waypoint("end", l.Line[n-1])
	return &model.PlannedRoute{
		Waypoints: []model.RouteWaypoint{from, to},
		Segments: []model.RouteSegment{{
			GPXOriginal: true, Mode: "routed", FromWaypoint: from.ID, ToWaypoint: to.ID, DistanceM: length, ElevationProfile: raw,
			Geometry: &model.GeoJSONLineString{Type: "LineString", Coordinates: coordinates},
		}},
		GeometryGeoJSON: geometry, ElevationProfile: raw, TotalDistanceM: &length,
	}, nil
}

// ReadGPXFile returns the lines of a GPX file in their order. A file with
// waypoints only has none. Every error is a *GPXFileError.
func ReadGPXFile(content []byte) ([]GPXFileLine, error) {
	if len(content) > MaxGPXFileBytes {
		return nil, unreadableGPX("bytes")
	}
	content = bytes.TrimPrefix(content, []byte("\ufeff"))
	if !utf8.Valid(content) {
		return nil, unreadableGPX("encoding")
	}
	r := gpxReader{inScope: map[string]int{}}
	decoder := xml.NewDecoder(bytes.NewReader(content))
	decoder.CharsetReader = func(string, io.Reader) (io.Reader, error) {
		r.encoding = true
		return nil, errors.New("not UTF-8")
	}
	for first := true; ; first = false {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) && r.opened {
			break
		}
		if err == nil {
			err = r.read(token, first)
		} else if r.encoding {
			err = unreadableGPX("encoding")
		}
		if _, ok := errors.AsType[*GPXFileError](err); err != nil && !ok {
			err = unreadableGPX("xml")
		}
		if err != nil {
			return nil, err
		}
	}
	if len(r.lines) == 0 && !r.marked {
		return nil, unreadableGPX("empty")
	}
	return r.lines, nil
}

var gpxChildren = map[string][]string{
	"gpx":    {"metadata", "name", "trk", "rte", "wpt"},
	"trk":    {"name", "type", "trkseg"},
	"rte":    {"name", "type", "rtept"},
	"trkseg": {"trkpt"},
	"trkpt":  {"ele"},
	"rtept":  {"ele"},
	"wpt":    {"ele"},
}

// gpxReader collects the lines while the decoder goes through the file.
type gpxReader struct {
	encoding, opened bool
	// inScope counts the open elements that declare each namespace.
	inScope   map[string]int
	declared  [][]string
	namespace string
	// stack names the open elements. Everything within an element that GPX does
	// not have at this place is empty, including extensions.
	stack []string
	text  strings.Builder

	points, waypoints, parts, source int
	distance                         float64
	lines                            []GPXFileLine
	marked                           bool // the file has a valid waypoint

	course *gpxCourse
	sample *gpxSample
}

type gpxSample struct {
	place  orb.Point
	valid  bool
	height *float64
}

func (r *gpxReader) read(token xml.Token, first bool) error {
	switch token := token.(type) {
	case xml.Directive:
		return unreadableGPX("doctype")
	case xml.ProcInst:
		if strings.EqualFold(token.Target, "xml") && !first {
			return unreadableGPX("xml")
		}
	case xml.CharData:
		if len(r.stack) == 0 && len(bytes.TrimSpace(token)) > 0 {
			return unreadableGPX("xml")
		}
		if r.collects() {
			r.text.Write(token)
		}
	case xml.StartElement:
		return r.open(token)
	case xml.EndElement:
		return r.close()
	}
	return nil
}

func (r *gpxReader) collects() bool {
	if len(r.stack) == 0 {
		return false
	}
	switch r.stack[len(r.stack)-1] {
	case "name", "type", "ele":
		return true
	}
	return false
}

// declare notes the namespaces of an element and reports whether its names are
// well-formed. The decoder accepts a prefix without a namespace and an attribute
// that occurs twice.
func (r *gpxReader) declare(element xml.StartElement) bool {
	var declared []string
	for _, a := range element.Attr {
		if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
			declared = append(declared, a.Value)
			r.inScope[a.Value]++
		}
	}
	r.declared = append(r.declared, declared)
	known := func(space string) bool {
		return space == "" || space == "xmlns" || space == "http://www.w3.org/XML/1998/namespace" || r.inScope[space] > 0
	}
	if !known(element.Name.Space) {
		return false
	}
	seen := make(map[xml.Name]bool, len(element.Attr))
	for _, a := range element.Attr {
		if !known(a.Name.Space) && a.Name.Space != "xml" || seen[a.Name] {
			return false
		}
		seen[a.Name] = true
	}
	return true
}

func (r *gpxReader) open(element xml.StartElement) error {
	if len(r.stack) >= maxGPXFileDepth {
		return unreadableGPX("depth")
	}
	if len(r.stack) == 0 && r.opened || !r.declare(element) {
		return unreadableGPX("xml")
	}
	name := element.Name.Local
	if len(r.stack) == 0 {
		if err := r.openRoot(element); err != nil {
			return err
		}
	} else if element.Name.Space != r.namespace || !isGPXChild(r.stack[len(r.stack)-1], name) {
		name = ""
	}
	r.stack = append(r.stack, name)
	switch name {
	case "trk", "rte":
		r.source++
		r.course = &gpxCourse{kind: name, source: r.source}
		return r.countPart()
	case "trkseg":
		r.course.startSegment()
		return r.countPart()
	case "wpt", "trkpt", "rtept":
		return r.openPoint(element, name)
	case "name", "type", "ele":
		r.text.Reset()
	}
	return nil
}

func (r *gpxReader) openRoot(element xml.StartElement) error {
	version := gpxAttribute(element, "version")
	if element.Name.Local != "gpx" || version != "1.0" && version != "1.1" ||
		element.Name.Space != "" && element.Name.Space != "http://www.topografix.com/GPX/"+strings.Replace(version, ".", "/", 1) {
		return unreadableGPX("format")
	}
	r.opened, r.namespace = true, element.Name.Space
	return nil
}

func (r *gpxReader) countPart() error {
	if r.parts++; r.parts > maxGPXFileParts {
		return unreadableGPX("parts")
	}
	return nil
}

func (r *gpxReader) openPoint(element xml.StartElement, name string) error {
	if r.points++; r.points > MaxGPXFilePoints {
		return unreadableGPX("points")
	}
	if name == "wpt" {
		if r.waypoints++; r.waypoints > maxGPXFileWaypoints {
			return unreadableGPX("waypoints")
		}
	}
	lng, lat := gpxNumber(gpxAttribute(element, "lon")), gpxNumber(gpxAttribute(element, "lat"))
	r.sample = &gpxSample{}
	if lng != nil && lat != nil {
		r.sample.place = canonicalPoint(orb.Point{*lng, *lat})
		r.sample.valid = validPoint(r.sample.place)
	}
	return nil
}

func (r *gpxReader) close() error {
	name := r.stack[len(r.stack)-1]
	r.stack = r.stack[:len(r.stack)-1]
	for _, space := range r.declared[len(r.declared)-1] {
		r.inScope[space]--
	}
	r.declared = r.declared[:len(r.declared)-1]
	switch name {
	case "name":
		if r.course != nil {
			r.course.name = gpxLabel(r.text.String())
		}
	case "type":
		r.course.sport = gpxLabel(r.text.String())
	case "ele":
		if r.sample.height == nil {
			r.sample.height = gpxNumber(r.text.String())
		}
	case "wpt":
		r.marked = r.marked || r.sample.valid
		r.sample = nil
	case "trkpt", "rtept":
		r.course.add(*r.sample)
		r.sample = nil
	case "trkseg":
		r.course.endSegment()
	case "trk", "rte":
		lines, length := r.course.finish()
		r.lines, r.course = append(r.lines, lines...), nil
		if r.distance += length; !(r.distance <= maxGPXDistanceM) {
			return unreadableGPX("distanceM")
		}
	}
	return nil
}

func isGPXChild(parent, name string) bool {
	return slices.Contains(gpxChildren[parent], name)
}

func gpxAttribute(element xml.StartElement, name string) string {
	for _, a := range element.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

var gpxNumberPattern = regexp.MustCompile(`^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[Ee][+-]?\d+)?$`)

// gpxNumber returns nil unless the text is a decimal number. Zero has no sign, so
// that the same place always has the same coordinates.
func gpxNumber(text string) *float64 {
	text = trimGPXText(text)
	if !gpxNumberPattern.MatchString(text) {
		return nil
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	if n == 0 {
		n = math.Abs(n)
	}
	return &n
}

// trimGPXText removes what the browser takes for white space.
func trimGPXText(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return r != '\u0085' && unicode.IsSpace(r) || r == '\ufeff' })
}

func gpxLabel(text string) string {
	text = trimGPXText(text)
	if utf8.RuneCountInString(text) <= MaxGPXNameRunes {
		return text
	}
	return string([]rune(text)[:MaxGPXNameRunes-1]) + "…"
}

// gpxCourse is a track or route while it is read. Its segments are joined if one
// begins where the one before ended. A broken segment interrupts that, even if
// the next one begins at the last known point. Separate tracks are never joined.
type gpxCourse struct {
	kind, name, sport string
	source, segments  int
	points            gpxRun
	broken            bool
	runs              []*gpxRun
	open              bool // the last run can go on
}

type gpxRun struct {
	line    orb.LineString
	heights []*float64
	length  float64
}

func (run *gpxRun) add(place orb.Point, height *float64) {
	if last := len(run.line) - 1; last >= 0 && run.line[last] == place {
		if run.heights[last] == nil {
			run.heights[last] = height
		}
		return
	}
	run.line, run.heights = append(run.line, place), append(run.heights, height)
}

func (c *gpxCourse) startSegment() {
	c.segments++
	c.points, c.broken = gpxRun{}, false
}

func (c *gpxCourse) add(s gpxSample) {
	if !s.valid {
		c.broken = true
		return
	}
	c.points.add(s.place, s.height)
}

func (c *gpxCourse) endSegment() {
	points := c.points
	if c.broken || len(points.line) < 2 {
		c.open = false
		return
	}
	if c.open {
		last := c.runs[len(c.runs)-1]
		c.open = last.line[len(last.line)-1] == points.line[0]
	}
	if c.open {
		points.length = c.runs[len(c.runs)-1].length
	}
	for i := 1; i < len(points.line); i++ {
		next := points.length + plannerDistance(points.line[i-1], points.line[i])
		if math.IsInf(next, 0) || !(next > points.length) {
			c.open = false
			return
		}
		points.length = next
	}
	if !c.open {
		c.runs, c.open = append(c.runs, &points), true
		return
	}
	last := c.runs[len(c.runs)-1]
	for i, place := range points.line {
		last.add(place, points.heights[i])
	}
	last.length = points.length
}

func (c *gpxCourse) finish() (lines []GPXFileLine, length float64) {
	if c.segments == 0 {
		c.endSegment()
	}
	for i, run := range c.runs {
		lines = append(lines, GPXFileLine{
			Kind: c.kind, Source: c.source, Part: i + 1, Parts: len(c.runs), Name: c.name, Type: c.sport, Line: run.line, Heights: run.heights,
		})
		length += run.length
	}
	return lines, length
}
