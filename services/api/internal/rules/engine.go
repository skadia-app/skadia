package rules

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"
	"github.com/paulmach/orb/planar"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// compareValues vergleicht zwei Werte typbasiert ohne fmt.Sprintf-Allokation.
func compareValues(a, b any) bool {
	switch va := a.(type) {
	case string:
		if vb, ok := b.(string); ok {
			return va == vb
		}
		return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
	case float64:
		switch vb := b.(type) {
		case float64:
			return va == vb
		case json.Number:
			if f, err := vb.Float64(); err == nil {
				return va == f
			}
		}
		return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
	case json.Number:
		switch vb := b.(type) {
		case json.Number:
			return va.String() == vb.String()
		case float64:
			if f, err := va.Float64(); err == nil {
				return f == vb
			}
		case string:
			return va.String() == vb
		}
		return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
	case bool:
		if vb, ok := b.(bool); ok {
			return va == vb
		}
		return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// toStringValue konvertiert einen Wert in einen String ohne fmt.Sprintf wenn möglich.
func toStringValue(v any) string {
	switch tv := v.(type) {
	case string:
		return tv
	case float64:
		return strconv.FormatFloat(tv, 'f', -1, 64)
	case json.Number:
		return tv.String()
	case bool:
		return strconv.FormatBool(tv)
	case int:
		return strconv.Itoa(tv)
	case int64:
		return strconv.FormatInt(tv, 10)
	}
	return fmt.Sprintf("%v", v)
}

type ConditionGroup struct {
	Logic      string      `json:"logic"`
	Conditions []Condition `json:"conditions"`
}

type Condition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value,omitempty"`
}

type Action struct {
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

type ActivityChange struct {
	Field string
	Value any
}

type SportTupleChange struct {
	SportType string
	SubType   string
}

// EvaluateGroups combines groups with AND, respecting the logic within each
// group. Persisted rules must go through Decide to preflight all dependencies.
func EvaluateGroups(groups []ConditionGroup, activity map[string]any) bool {
	if len(groups) == 0 {
		return false
	}
	for _, g := range groups {
		logic := normalizedLogic(g.Logic)
		if len(g.Conditions) == 0 || logic == "" {
			return false
		}
		matched := logic == "and"
		for _, c := range g.Conditions {
			if evalCondition(c, activity) != (logic == "and") {
				matched = logic == "or"
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func Evaluate(conditions []Condition, activity map[string]any) bool {
	return EvaluateGroups([]ConditionGroup{{Conditions: conditions}}, activity)
}

func compareScalar(c Condition, val any) bool {
	switch c.Op {
	case "eq":
		return compareValues(val, c.Value)
	case "neq":
		return !compareValues(val, c.Value)
	case "gt", "lt", "gte", "lte":
		have, okHave := toFloatOK(val)
		want, okWant := toFloatOK(c.Value)
		if !okHave || !okWant {
			return false
		}
		return compareFloat(have, want, c.Op)
	case "contains":
		return strings.Contains(strings.ToLower(toStringValue(val)), strings.ToLower(toStringValue(c.Value)))
	case "not_contains":
		return !strings.Contains(strings.ToLower(toStringValue(val)), strings.ToLower(toStringValue(c.Value)))
	case "starts_with":
		return strings.HasPrefix(strings.ToLower(toStringValue(val)), strings.ToLower(toStringValue(c.Value)))
	case "ends_with":
		return strings.HasSuffix(strings.ToLower(toStringValue(val)), strings.ToLower(toStringValue(c.Value)))
	case "in":
		return evalIn(val, c.Value)
	case "not_in":
		return !evalIn(val, c.Value)
	case "is_null":
		return val == nil
	case "is_not_null":
		return val != nil
	case "between":
		lo, hi, okRange := parseBetweenRange(c.Value)
		if !okRange {
			return false
		}
		fVal, okVal := toFloatOK(val)
		if !okVal {
			return false
		}
		return fVal >= lo && fVal <= hi
	default:
		return false
	}
}

// evalGeofence checks whether a point (start, end, or precomputed track result)
// is inside (or outside) a geofence circle or polygon.
// op is ignored for geofence conditions — spatial logic is determined by mode (inside/outside).
func evalGeofence(c Condition, activity map[string]any) bool {
	params, ok := toStringMap(c.Value)
	if !ok {
		return false
	}
	check, _ := params["check"].(string)
	if check == "" {
		check = "start" // default for backwards compatibility
	}
	mode, _ := params["mode"].(string)
	shape, _ := params["shape"].(string)
	if shape == "" {
		shape = "circle"
	}

	var pLat, pLon float64
	switch check {
	case "end":
		endLat, latOK := activity["end_lat"]
		endLon, lonOK := activity["end_lon"]
		if !latOK || !lonOK || endLat == nil || endLon == nil {
			return false
		}
		pLat = toFloat(endLat)
		pLon = toFloat(endLon)
	case "track", "dwell":
		// Read the precomputed track/dwell result from the activity map. A
		// condition with missing or invalid geometry never matches, in either
		// mode, so "outside" cannot match every activity by accident.
		spec, ok := parseGeofenceTrackSpec(params)
		if !ok {
			return false
		}
		val, exists := activity[spec.Key]
		if !exists {
			return false
		}
		inside, ok := val.(bool)
		if !ok {
			return false
		}
		if mode == "outside" {
			return !inside
		}
		return inside
	default: // "start"
		startLat, latOK := activity["start_lat"]
		startLon, lonOK := activity["start_lon"]
		if !latOK || !lonOK || startLat == nil || startLon == nil {
			return false
		}
		pLat = toFloat(startLat)
		pLon = toFloat(startLon)
	}

	var inside bool
	switch shape {
	case "polygon":
		polyStr, _ := params["polygon"].(string)
		if polyStr == "" {
			return false
		}
		inside = pointInGeoJSONPolygon(pLat, pLon, polyStr)
	default: // "circle"
		lat, okLat := toFloatOK(params["lat"])
		lon, okLon := toFloatOK(params["lon"])
		radiusM, okRadius := toFloatOK(params["radius_m"])
		if !okLat || !okLon || !okRadius {
			return false
		}
		inside = HaversineM(pLat, pLon, lat, lon) <= radiusM
	}

	if mode == "outside" {
		return !inside
	}
	return inside
}

// GeofenceTrackSpec is the parsed geometry of a geofence condition whose
// result is precomputed from the activity track (check "track" or "dwell").
type GeofenceTrackSpec struct {
	// Key is the activity-map key the precomputed result is stored under.
	Key string
	// Dwell is true for check "dwell".
	Dwell bool
	// Polygon is the GeoJSON polygon for track checks with shape "polygon";
	// empty for circle checks.
	Polygon   string
	Lat       float64
	Lon       float64
	RadiusM   float64
	MinDwellS int
}

// ParseGeofenceTrackSpec parses a geofence condition value with check "track"
// or "dwell" using the same rules the engine applies when it evaluates the
// condition. ok is false for other checks and for missing or invalid geometry
// (see parseGeofenceCircle); callers must then skip precomputation.
func ParseGeofenceTrackSpec(value any) (GeofenceTrackSpec, bool) {
	params, ok := toStringMap(value)
	if !ok {
		return GeofenceTrackSpec{}, false
	}
	return parseGeofenceTrackSpec(params)
}

func parseGeofenceTrackSpec(params map[string]any) (GeofenceTrackSpec, bool) {
	check, _ := params["check"].(string)
	if check != "track" && check != "dwell" {
		return GeofenceTrackSpec{}, false
	}
	spec := GeofenceTrackSpec{Dwell: check == "dwell"}
	if spec.Dwell {
		seconds, ok := parseGeofenceMinDwell(params)
		if !ok {
			return GeofenceTrackSpec{}, false
		}
		spec.MinDwellS = seconds
	}
	var geometry any
	switch params["shape"] {
	case "polygon":
		raw, _ := params["polygon"].(string)
		rings, ok := parsePolygon(raw)
		if !ok {
			return GeofenceTrackSpec{}, false
		}
		spec.Polygon = raw
		geometry = rings
	case "circle", "", nil:
		lat, lon, radius, ok := parseGeofenceCircle(params)
		if !ok {
			return GeofenceTrackSpec{}, false
		}
		spec.Lat, spec.Lon, spec.RadiusM = lat, lon, radius
		geometry = []float64{lat, lon, radius}
	default:
		return GeofenceTrackSpec{}, false
	}
	payload, _ := json.Marshal([]any{geometry, spec.MinDwellS})
	hash := sha256.Sum256(payload)
	spec.Key = fmt.Sprintf("_geofence_%s_%x", check, hash[:8])
	return spec, true
}

// parseGeofenceCircle reads the circle geometry of a geofence condition. It
// requires finite numbers (numeric strings accepted) with lat in [-90, 90],
// lon in [-180, 180] and radius_m > 0.
func parseGeofenceCircle(params map[string]any) (lat, lon, radiusM float64, ok bool) {
	lat, okLat := toFloatOK(params["lat"])
	lon, okLon := toFloatOK(params["lon"])
	radiusM, okRadius := toFloatOK(params["radius_m"])
	if !okLat || !okLon || !okRadius {
		return 0, 0, 0, false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 || radiusM <= 0 {
		return 0, 0, 0, false
	}
	return lat, lon, radiusM, true
}

// Keep legacy numeric strings readable, but never truncate a fractional duration.
func parseGeofenceMinDwell(params map[string]any) (int, bool) {
	f, ok := toFloatOK(params["min_dwell_s"])
	if !ok || f < 0 || f > math.MaxInt32 || f != math.Trunc(f) {
		return 0, false
	}
	return int(f), true
}

func GeofenceTrackKey(params map[string]any) string {
	return geofenceKey("track", params)
}

func GeofenceDwellKey(params map[string]any) string {
	return geofenceKey("dwell", params)
}

func geofenceKey(check string, params map[string]any) string {
	p := make(map[string]any, len(params)+1)
	maps.Copy(p, params)
	p["check"] = check
	spec, _ := parseGeofenceTrackSpec(p)
	return spec.Key
}

// pointInGeoJSONPolygon checks whether (lat, lon) lies inside a GeoJSON
// Polygon using paulmach/orb/planar.PolygonContains.
func pointInGeoJSONPolygon(lat, lon float64, geoJSONStr string) bool {
	g, err := geojson.UnmarshalGeometry([]byte(geoJSONStr))
	if err != nil {
		return false
	}
	poly, ok := g.Geometry().(orb.Polygon)
	if !ok {
		return false
	}
	return planar.PolygonContains(poly, orb.Point{lon, lat})
}

// HaversineM returns the great-circle distance in meters between two WGS-84 points.
// Delegates to geo.DistanceHaversine.
func HaversineM(lat1, lon1, lat2, lon2 float64) float64 {
	return geo.DistanceHaversine(lat1, lon1, lat2, lon2)
}

func segmentID(raw any, params map[string]any) string {
	if params != nil {
		if id, ok := params["segment_id"]; ok {
			return toStringValue(id)
		}
	}
	return toStringValue(raw)
}

func compareFloat(actual, want float64, op string) bool {
	switch op {
	case "eq":
		return actual == want
	case "lte":
		return actual <= want
	case "lt":
		return actual < want
	case "gte":
		return actual >= want
	case "gt":
		return actual > want
	}
	return false
}

// ParsedBranch is a pre-parsed branch structure with typed ConditionGroups.
type ParsedBranch struct {
	Type            string           `json:"type"`
	ConditionGroups []ConditionGroup `json:"condition_groups"`
	Actions         json.RawMessage  `json:"actions"`
}

// ParseBranches deserializes a branches JSON blob. Returns nil on error or empty input.
func ParseBranches(raw json.RawMessage) []ParsedBranch {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var branches []ParsedBranch
	if err := json.Unmarshal(raw, &branches); err != nil {
		return nil
	}
	return branches
}

// actionParams is the consolidated struct for all action parameter fields.
// A single Unmarshal covers all action types, eliminating repeated per-case allocations.
type actionParams struct {
	GearID          string   `json:"gear_id"`
	TagID           string   `json:"tag_id"`
	Visibility      string   `json:"visibility"`
	SportType       string   `json:"sport_type"`
	SubType         string   `json:"sub_type"`
	Template        string   `json:"template"`
	OverwriteManual bool     `json:"overwrite_manual"`
	OnlyIfEmpty     *bool    `json:"only_if_empty"`
	Intensity       string   `json:"intensity"`
	Field           string   `json:"field"`
	Areas           []string `json:"areas"`
	Counts          any      `json:"counts"`
	Value           any      `json:"value"`
	URL             string   `json:"url,omitempty"`
	ScheduleID      string   `json:"schedule_id,omitempty"`
}

// Apply returns one change per affected field, in action order.
func Apply(actions []Action) []ActivityChange {
	var changes []ActivityChange
	for _, write := range ActionWrites(actions) {
		changes = append(changes, write.Fields()...)
	}
	return changes
}

func (w ActivityChange) Fields() []ActivityChange {
	if c, ok := w.Value.(CountingChange); ok {
		return c.Fields()
	}
	return []ActivityChange{w}
}

// ActionWrites keeps all fields of one action together for persistence.
func ActionWrites(actions []Action) []ActivityChange {
	var changes []ActivityChange
	for _, action := range actions {
		if write, ok := action.write(); ok {
			changes = append(changes, write)
		}
	}
	return changes
}

func (a Action) write() (ActivityChange, bool) {
	var p actionParams
	if err := json.Unmarshal(a.Params, &p); err != nil {
		return ActivityChange{}, false
	}
	switch a.Action {
	case "set_gear":
		return ActivityChange{Field: "gear_id", Value: p.GearID}, p.GearID != ""
	case "add_tag", "remove_tag":
		return ActivityChange{Field: a.Action, Value: p.TagID}, p.TagID != ""
	case "set_visibility":
		return ActivityChange{Field: "visibility", Value: p.Visibility}, p.Visibility != ""
	case "set_sport_type":
		tuple := SportTupleChange{SportType: p.SportType, SubType: p.SubType}
		return ActivityChange{Field: "sport_tuple", Value: tuple}, p.SportType != ""
	case "prepend_title", "append_title", "set_description":
		edit := TextEdit{Text: p.Template, OverwriteManual: p.OverwriteManual, OnlyIfEmpty: p.OnlyIfEmpty == nil || *p.OnlyIfEmpty}
		return ActivityChange{Field: a.Action, Value: edit}, p.Template != ""
	case "set_name":
		return ActivityChange{Field: "set_name_template", Value: p.Template}, p.Template != ""
	case "set_intensity":
		return ActivityChange{Field: "intensity", Value: p.Intensity}, p.Intensity != ""
	case "set_indoor", "set_electric", "set_virtual", "set_commute":
		var params map[string]any
		if err := json.Unmarshal(a.Params, &params); err != nil {
			return ActivityChange{}, false
		}
		m, ok := modifierForAction(a.Action)
		if !ok {
			return ActivityChange{}, false
		}
		value, valid := modifierBool(params, m.Param)
		return ActivityChange{Field: m.Field, Value: value}, valid
	case "set_counting":
		c, ok := NewCountingChange(p.Areas, p.Counts)
		return ActivityChange{Field: "counting", Value: c}, ok
	case "set_field":
		// Rules stored before save-time validation still need an allowed
		// column and a strict boolean value.
		b, isBool := p.Value.(bool)
		if _, allowed := AllowedSetFieldBoolColumns[p.Field]; !allowed || !isBool {
			return ActivityChange{}, false
		}
		if c, legacy := LegacyCountingChange(p.Field, b); legacy {
			return ActivityChange{Field: "counting", Value: c}, true
		}
		return ActivityChange{Field: p.Field, Value: b}, true
	case "notify":
		return ActivityChange{Field: "notify", Value: p.Template}, p.Template != ""
	case "webhook":
		return ActivityChange{Field: "webhook", Value: p.URL}, p.URL != ""
	case "run_task":
		return ActivityChange{Field: "run_task", Value: p.ScheduleID}, p.ScheduleID != ""
	default:
		return ActivityChange{}, false
	}
}

// AllowedSetFieldBoolColumns includes legacy exclusion aliases. The engine
// translates them into a counting write before touching activity columns.
var AllowedSetFieldBoolColumns = map[string]struct{}{
	"is_round_trip":        {},
	"is_indoor":            {},
	"is_electric":          {},
	"is_virtual":           {},
	"is_commute":           {},
	"exclude_from_stats":   {},
	"exclude_from_heatmap": {},
	"hide_map":             {},
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// toFloatOK converts a numeric value to a finite float64. Strings are accepted
// when they parse as a finite number after trimming; empty, non-numeric, NaN
// and infinite inputs and unsupported types report false.
func toFloatOK(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int8:
		f = float64(n)
	case int16:
		f = float64(n)
	case int32:
		f = float64(n)
	case int64:
		f = float64(n)
	case uint:
		f = float64(n)
	case uint8:
		f = float64(n)
	case uint16:
		f = float64(n)
	case uint32:
		f = float64(n)
	case uint64:
		f = float64(n)
	case json.Number:
		parsed, err := n.Float64()
		if err != nil {
			return 0, false
		}
		f = parsed
	case string:
		trimmed := strings.TrimSpace(n)
		if trimmed == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if !isFinite(f) {
		return 0, false
	}
	return f, true
}

// parseBetweenRange parses a "lo,hi" value with exactly one comma and two
// finite numbers.
func parseBetweenRange(v any) (lo, hi float64, ok bool) {
	raw, isString := v.(string)
	if !isString {
		return 0, 0, false
	}
	if strings.Count(raw, ",") != 1 {
		return 0, 0, false
	}
	parts := strings.SplitN(raw, ",", 2)
	lo, okLo := toFloatOK(parts[0])
	hi, okHi := toFloatOK(parts[1])
	if !okLo || !okHi || lo > hi {
		return 0, 0, false
	}
	return lo, hi, true
}

func toFloat(v any) float64 {
	f, _ := toFloatOK(v)
	return f
}

func ToFloat(v any) float64 { return toFloat(v) }

func evalIn(val, list any) bool {
	s := toStringValue(val)
	switch items := list.(type) {
	case []any:
		for _, item := range items {
			if toStringValue(item) == s {
				return true
			}
		}
	case []string:
		if slices.Contains(items, s) {
			return true
		}
	}
	return false
}

func toStringMap(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, false
	}
	return m, true
}
