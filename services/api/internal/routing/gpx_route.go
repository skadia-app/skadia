package routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	MaxGPXNameRunes = 200
	maxGPXDistanceM = 1_000_000_000
	axisToleranceM  = 0.01
)

var (
	ErrGPXSize = errors.New("route exceeds GPX limits")
	errProfile = errors.New("invalid route elevation profile")
)

type GPXLeg struct {
	Line     orb.LineString
	axis     []float64
	profile  []ElevationPoint
	original bool
	mode     string
}

type GPXPath struct {
	Line    orb.LineString
	Legs    []GPXLeg
	Profile []ElevationPoint
}

// DecodeRouteJSON accepts exactly one JSON value with known fields. The
// import envelope, geometry and nested profiles share this contract.
func DecodeRouteJSON(raw []byte, target any) error {
	if !json.Valid(raw) {
		return errLine
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// Require both fields. A missing height is represented by explicit JSON null.
func readProfile(raw json.RawMessage) ([]ElevationPoint, error) {
	var samples []struct {
		Distance *float64        `json:"dist_m"`
		Height   json.RawMessage `json:"ele_m"`
	}
	if DecodeRouteJSON(raw, &samples) != nil {
		return nil, errProfile
	}
	profile := make([]ElevationPoint, len(samples))
	for i, p := range samples {
		if p.Distance == nil || i == 0 && *p.Distance != 0 || i > 0 && *p.Distance <= profile[i-1].DistM ||
			json.Unmarshal(p.Height, &profile[i].EleM) != nil {
			return nil, errProfile
		}
		profile[i].DistM = *p.Distance
	}
	return profile, nil
}

func sameHeight(a, b *float64) bool { return a == b || a != nil && b != nil && *a == *b }

func validateProfile(raw json.RawMessage, expected []ElevationPoint) error {
	got, err := readProfile(raw)
	if err != nil || !slices.EqualFunc(got, expected, func(a, b ElevationPoint) bool {
		return math.Abs(a.DistM-b.DistM) <= axisToleranceM && sameHeight(a.EleM, b.EleM)
	}) {
		return errProfile
	}
	return nil
}

func gpxLeg(s *model.RouteSegment) (GPXLeg, error) {
	var leg GPXLeg
	if s.Mode != "routed" && s.Mode != "offroad" || s.DistanceM < 0 || s.TotalDistanceM != nil && *s.TotalDistanceM < 0 ||
		s.ElevationGain < 0 || s.ElevationLoss < 0 {
		return leg, errLine
	}
	leg.original, leg.mode = s.GPXOriginal, s.Mode
	var err error
	leg.Line, err = SegmentLine(*s, true)
	if err != nil {
		return leg, err
	}
	leg.axis = make([]float64, len(leg.Line))
	for i := 1; i < len(leg.Line); i++ {
		leg.axis[i] = leg.axis[i-1] + plannerDistance(leg.Line[i-1], leg.Line[i])
		if !(leg.axis[i] > leg.axis[i-1]) {
			return leg, errLine
		}
	}
	length := leg.axis[len(leg.axis)-1]
	if length > maxGPXDistanceM {
		return leg, ErrGPXSize
	}
	if len(s.ElevationProfile) > 0 {
		leg.profile, err = readProfile(s.ElevationProfile)
		if err != nil {
			return leg, err
		}
	}
	if s.GPXOriginal {
		err = leg.normalizeOriginalLeg(s, length)
		return leg, err
	}
	if len(leg.profile) == 0 {
		// A leg with no samples must leave a gap even between known endpoints.
		leg.profile = []ElevationPoint{{}, {DistM: length / 2}, {DistM: length}}
	}
	end := leg.profile[len(leg.profile)-1].DistM
	if end <= 0 || math.Abs(end-length) > length*0.02+50 {
		return leg, errProfile
	}
	return leg, nil
}

// An original leg has one file height per vertex. Validate its reported
// distances before replacing them and its climb totals with derived values.
func (leg *GPXLeg) normalizeOriginalLeg(s *model.RouteSegment, length float64) error {
	if s.Mode != "routed" || s.Smooth || len(s.ControlPoints)+len(s.ApproachFrom)+len(s.ApproachTo) > 0 ||
		s.ElevationEstimated != nil && *s.ElevationEstimated || len(leg.profile) != len(leg.Line) ||
		math.Abs(s.DistanceM-length) > axisToleranceM || s.TotalDistanceM != nil && math.Abs(*s.TotalDistanceM-length) > axisToleranceM {
		return errProfile
	}
	var attributes []json.RawMessage
	if len(s.SubSegments) > 0 && (json.Unmarshal(s.SubSegments, &attributes) != nil || len(attributes) > 0) {
		return errLine
	}
	for i := range leg.profile {
		if math.Abs(leg.profile[i].DistM-leg.axis[i]) > axisToleranceM {
			return errProfile
		}
		leg.profile[i].DistM = leg.axis[i]
	}
	s.DistanceM = length
	if s.TotalDistanceM != nil {
		s.TotalDistanceM = new(length)
	}
	s.ElevationGain, s.ElevationLoss = climbOf(leg.profile)
	if math.IsInf(s.ElevationGain+s.ElevationLoss, 0) {
		return errProfile
	}
	var err error
	s.ElevationProfile, err = json.Marshal(leg.profile)
	return err
}

// appendLeg joins the shared sample once. A file value wins over an
// adjacent calculated value even when missing. Between two file values
// the first known height wins.
func (path *GPXPath) appendLeg(leg GPXLeg) error {
	samples := leg.profile
	start := 0.0
	line := leg.Line
	if n := len(path.Profile); n > 0 {
		prev := &path.Profile[n-1]
		start = prev.DistM
		before := &path.Legs[len(path.Legs)-1]
		if leg.original && (!before.original || prev.EleM == nil) {
			prev.EleM = samples[0].EleM
		}
		samples = samples[1:]
		line = line[1:]
	}
	for _, p := range samples {
		p.DistM += start
		if n := len(path.Profile); n > 0 && p.DistM <= path.Profile[n-1].DistM {
			return errProfile
		}
		path.Profile = append(path.Profile, p)
	}
	path.Line = append(path.Line, line...)
	path.Legs = append(path.Legs, leg)
	return nil
}

func validateGPXWaypoints(r *model.PlannedRoute) error {
	if len(r.Segments) == 0 || len(r.Waypoints) != len(r.Segments)+1 {
		return errLine
	}
	seen := make(map[string]bool)
	for i, wp := range r.Waypoints {
		kind := "via"
		if i == 0 {
			kind = "start"
		} else if i == len(r.Segments) {
			kind = "end"
		}
		if wp.Type != kind || strings.TrimSpace(wp.ID) == "" || seen[wp.ID] {
			return errLine
		}
		seen[wp.ID] = true
	}
	return nil
}

func matchesWaypoint(wp model.RouteWaypoint, id string, endpoint orb.Point) bool {
	return id == wp.ID && canonicalPoint(orb.Point{wp.LatLng[1], wp.LatLng[0]}) == endpoint
}

// BuildGPXPath derives the authoritative line and elevation axis for both
// imported drafts and later edits. No distances are allocated as sample grids.
func BuildGPXPath(r *model.PlannedRoute) (*GPXPath, error) {
	if err := validateGPXWaypoints(r); err != nil {
		return nil, err
	}
	path := new(GPXPath)
	count := 0
	var distance float64
	for i := range r.Segments {
		s := &r.Segments[i]
		if s.Geometry == nil {
			return nil, errLine
		}
		count += len(s.Geometry.Coordinates) + len(s.ApproachFrom) + len(s.ApproachTo)
		if count > 100_000 {
			return nil, ErrGPXSize
		}
		leg, err := gpxLeg(s)
		if err != nil {
			return nil, err
		}
		if !matchesWaypoint(r.Waypoints[i], s.FromWaypoint, leg.Line[0]) ||
			!matchesWaypoint(r.Waypoints[i+1], s.ToWaypoint, leg.Line[len(leg.Line)-1]) {
			return nil, errLine
		}
		distance += leg.axis[len(leg.axis)-1]
		if err := path.appendLeg(leg); err != nil {
			return nil, err
		}
		if len(path.Line) > 50_000 || distance > maxGPXDistanceM || path.Profile[len(path.Profile)-1].DistM > maxGPXDistanceM {
			return nil, ErrGPXSize
		}
	}
	return path, nil
}

func validateRedundantLine(raw string, line orb.LineString) error {
	var g struct {
		Type        string       `json:"type"`
		Coordinates [][]*float64 `json:"coordinates"`
	}
	if DecodeRouteJSON([]byte(raw), &g) != nil || g.Type != "LineString" || len(g.Coordinates) != len(line) {
		return errLine
	}
	for i, p := range g.Coordinates {
		if len(p) != 2 || p[0] == nil || p[1] == nil || canonicalPoint(orb.Point{*p[0], *p[1]}) != line[i] {
			return errLine
		}
	}
	return nil
}

// NormalizeGPXMetadata applies the import rules without rewriting stored
// geometry or profiles on a rename or a server-side copy.
func NormalizeGPXMetadata(r *model.PlannedRoute) error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || utf8.RuneCountInString(r.Name) > MaxGPXNameRunes || strings.TrimSpace(r.Profile) == "" ||
		r.EstimatedTimeMin != nil && *r.EstimatedTimeMin < 0 ||
		r.TotalDistanceM != nil && *r.TotalDistanceM <= 0 ||
		r.TotalElevationGain != nil && *r.TotalElevationGain < 0 ||
		r.TotalElevationLoss != nil && *r.TotalElevationLoss < 0 ||
		r.RoutingEngine != nil && *r.RoutingEngine != "badrouter" && *r.RoutingEngine != "brouter" {
		return errors.New("invalid route metadata")
	}
	return nil
}

func NormalizeGPXRoute(r *model.PlannedRoute) (*GPXPath, error) {
	if err := NormalizeGPXMetadata(r); err != nil {
		return nil, err
	}
	path, err := BuildGPXPath(r)
	if err != nil {
		return nil, err
	}
	if err := validateRedundantLine(r.GeometryGeoJSON, path.Line); err != nil {
		return nil, err
	}
	r.GeometryGeoJSON, err = LineJSON(path.Line)
	if err != nil {
		return nil, err
	}
	if !HasGPXOriginal(r.Segments) {
		if err := path.validateReplacementProfile(r); err != nil {
			return nil, err
		}
		return path, nil
	}
	if err := path.normalizeGPXTotals(r); err != nil {
		return nil, err
	}
	r.ElevationProfile, err = json.Marshal(path.Profile)
	return path, err
}

// After a confirmed full replacement the planner may have no heights.
// A supplied axis must still match the completed legs.
func (path *GPXPath) validateReplacementProfile(r *model.PlannedRoute) error {
	if len(r.ElevationProfile) > 0 && !bytes.Equal(r.ElevationProfile, []byte("null")) {
		if err := validateProfile(r.ElevationProfile, path.Profile); err != nil {
			return err
		}
	}
	if r.TotalDistanceM != nil && math.Abs(*r.TotalDistanceM-path.Profile[len(path.Profile)-1].DistM) > axisToleranceM {
		return errProfile
	}
	return nil
}

func (path *GPXPath) normalizeGPXTotals(r *model.PlannedRoute) error {
	if !slices.ContainsFunc(r.Segments, func(s model.RouteSegment) bool { return !s.GPXOriginal }) && r.RoutingEngine != nil {
		return errLine
	}
	length := path.Profile[len(path.Profile)-1].DistM
	if r.TotalDistanceM == nil || math.Abs(*r.TotalDistanceM-length) > axisToleranceM {
		return errProfile
	}
	if err := validateProfile(r.ElevationProfile, path.Profile); err != nil {
		return err
	}
	r.TotalDistanceM = new(length)
	r.TotalElevationGain, r.TotalElevationLoss = nil, nil
	if !slices.ContainsFunc(path.Profile, func(p ElevationPoint) bool { return p.EleM == nil }) {
		up, down := climbOf(path.Profile)
		if math.IsInf(up+down, 0) {
			return errProfile
		}
		r.TotalElevationGain, r.TotalElevationLoss = &up, &down
	}
	return nil
}
