package rules

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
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
	Value any    `json:"value"`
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

// EvaluateGroups evaluates a slice of ConditionGroups against an activity map.
// Each group is evaluated independently by evalGroup (which respects the
// group's own "logic" field for AND/OR within the group). Multiple groups are
// always combined with AND: all groups must match for the overall result to be
// true. OR logic between groups is not supported; use a single group with
// logic="or" if you need any-condition semantics.
func EvaluateGroups(groups []ConditionGroup, activity map[string]any) bool {
	for _, g := range groups {
		if !evalGroup(g, activity) {
			return false
		}
	}
	return true
}

func Evaluate(conditions []Condition, activity map[string]any) bool {
	for _, c := range conditions {
		if !evalCondition(c, activity) {
			return false
		}
	}
	return true
}

func evalGroup(g ConditionGroup, activity map[string]any) bool {
	if len(g.Conditions) == 0 {
		return true
	}
	if g.Logic == "or" {
		for _, c := range g.Conditions {
			if evalCondition(c, activity) {
				return true
			}
		}
		return false
	}
	for _, c := range g.Conditions {
		if !evalCondition(c, activity) {
			return false
		}
	}
	return true
}

func evalCondition(c Condition, activity map[string]any) bool {
	if c.Field == "sport_tuple" {
		return evalSportTupleIn(c, activity)
	}
	if isSportTraitConditionField(c.Field) {
		return evalSportTraitIn(c, activity)
	}
	if c.Field == "geofence" {
		return evalGeofence(c, activity)
	}
	if c.Field == "avg_pace_min_km" || c.Field == "min_pace_min_km" || c.Field == "max_pace_min_km" {
		return evalPace(c, activity)
	}
	if c.Field == "season" {
		return evalSeason(c, activity)
	}
	if c.Field == "has_lift" {
		liftCount := toFloat(activity["lift_count"])
		match := liftCount > 0
		if c.Op == "eq" {
			want := toStringValue(c.Value) == "true"
			return match == want
		}
		return match
	}
	if c.Field == "has_tag" {
		return evalHasTag(c, activity)
	}
	if c.Field == "has_segment_effort" || c.Field == "segment_effort_rank" || c.Field == "segment_effort_time_s" {
		return evalSegment(c, activity)
	}
	if c.Field == "time_of_day" || c.Field == "tags" || c.Field == "has_sensor_type" || c.Field == "sensor_device_ids" {
		return evalArrayContains(c, activity)
	}

	val, ok := activity[c.Field]
	if !ok {
		return false
	}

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
		inside, _ := val.(bool)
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
	// Dwell is true for check "dwell"; dwell checks always use the circle.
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
	switch check {
	case "track":
		shape, _ := params["shape"].(string)
		if shape == "polygon" {
			polygon, _ := params["polygon"].(string)
			if strings.TrimSpace(polygon) == "" {
				return GeofenceTrackSpec{}, false
			}
			return GeofenceTrackSpec{Key: geofenceTrackKey(params), Polygon: polygon}, true
		}
		lat, lon, radiusM, ok := parseGeofenceCircle(params)
		if !ok {
			return GeofenceTrackSpec{}, false
		}
		return GeofenceTrackSpec{Key: geofenceTrackKey(params), Lat: lat, Lon: lon, RadiusM: radiusM}, true
	case "dwell":
		lat, lon, radiusM, ok := parseGeofenceCircle(params)
		if !ok {
			return GeofenceTrackSpec{}, false
		}
		minDwell, ok := parseGeofenceMinDwell(params)
		if !ok {
			return GeofenceTrackSpec{}, false
		}
		return GeofenceTrackSpec{
			Key: geofenceDwellKey(params), Dwell: true,
			Lat: lat, Lon: lon, RadiusM: radiusM, MinDwellS: minDwell,
		}, true
	default:
		return GeofenceTrackSpec{}, false
	}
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

// parseGeofenceMinDwell reads min_dwell_s of a dwell geofence. An absent or
// null value means no minimum (0); a present value must be a finite number
// in [0, MaxInt32].
func parseGeofenceMinDwell(params map[string]any) (int, bool) {
	raw, present := params["min_dwell_s"]
	if !present || raw == nil {
		return 0, true
	}
	f, ok := toFloatOK(raw)
	if !ok || f < 0 || f > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// GeofenceTrackKey returns the activity-map key for a precomputed track intersection result.
func GeofenceTrackKey(params map[string]any) string {
	return geofenceTrackKey(params)
}

func geofenceTrackKey(params map[string]any) string {
	shape, _ := params["shape"].(string)
	if shape == "" {
		shape = "circle"
	}
	if shape == "polygon" {
		polyStr, _ := params["polygon"].(string)
		h := fnv.New32a()
		h.Write([]byte(polyStr))
		return fmt.Sprintf("_geofence_track_polygon_%x", h.Sum32())
	}
	lat := toFloat(params["lat"])
	lon := toFloat(params["lon"])
	radiusM := toFloat(params["radius_m"])
	return fmt.Sprintf("_geofence_track_circle_%.6f_%.6f_%d", lat, lon, int(radiusM))
}

func geofenceDwellKey(params map[string]any) string {
	lat := toFloat(params["lat"])
	lon := toFloat(params["lon"])
	radiusM := toFloat(params["radius_m"])
	minDwell := int(toFloat(params["min_dwell_s"]))
	return fmt.Sprintf("_geofence_dwell_%.6f_%.6f_%d_%d", lat, lon, int(radiusM), minDwell)
}

// GeofenceDwellKey returns the activity-map key for a precomputed dwell result.
func GeofenceDwellKey(params map[string]any) string {
	return geofenceDwellKey(params)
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

func evalPace(c Condition, activity map[string]any) bool {
	var speedField string
	switch c.Field {
	case "min_pace_min_km":
		speedField = "max_speed_ms"
	case "max_pace_min_km":
		speedField = "min_speed_ms"
	default:
		speedField = "avg_speed_ms"
	}
	speedMS := toFloat(activity[speedField])
	if speedMS <= 0 {
		return false
	}
	paceMinKm := 1000.0 / (speedMS * 60.0)
	want, okWant := toFloatOK(c.Value)
	if !okWant {
		return false
	}
	switch c.Op {
	case "lte":
		return paceMinKm <= want
	case "lt":
		return paceMinKm < want
	case "gte":
		return paceMinKm >= want
	case "gt":
		return paceMinKm > want
	case "eq":
		return math.Abs(paceMinKm-want) < 0.01
	}
	return false
}

func evalSeason(c Condition, activity map[string]any) bool {
	month := int(toFloat(activity["month"]))
	var actual string
	switch {
	case month >= 3 && month <= 5:
		actual = "spring"
	case month >= 6 && month <= 8:
		actual = "summer"
	case month >= 9 && month <= 11:
		actual = "autumn"
	default:
		actual = "winter"
	}
	want := toStringValue(c.Value)
	if c.Op == "eq" {
		return actual == want
	}
	if c.Op == "neq" {
		return actual != want
	}
	return false
}

func evalHasTag(c Condition, activity map[string]any) bool {
	tags, ok := activity["tags"]
	if !ok {
		return c.Op == "neq" // no tags → tag is absent → neq is true
	}
	wantTag := toStringValue(c.Value)
	found := false
	switch ts := tags.(type) {
	case []string:
		found = slices.Contains(ts, wantTag)
	case []any:
		for _, t := range ts {
			if toStringValue(t) == wantTag {
				found = true
				break
			}
		}
	}
	if c.Op == "neq" {
		return !found
	}
	return found
}

func evalArrayContains(c Condition, activity map[string]any) bool {
	val, ok := activity[c.Field]
	if !ok {
		return false
	}
	want := toStringValue(c.Value)
	switch arr := val.(type) {
	case []string:
		if slices.Contains(arr, want) {
			return c.Op != "not_contains"
		}
	case []any:
		for _, item := range arr {
			if toStringValue(item) == want {
				return c.Op != "not_contains"
			}
		}
	}
	return c.Op == "not_contains"
}

func evalSegment(c Condition, activity map[string]any) bool {
	efforts, ok := activity["segment_efforts"]
	if !ok {
		return false
	}
	var effortList []map[string]any
	switch e := efforts.(type) {
	case []map[string]any:
		effortList = e
	case []any:
		for _, item := range e {
			if m, ok := item.(map[string]any); ok {
				effortList = append(effortList, m)
			}
		}
	}
	params, _ := toStringMap(c.Value)
	switch c.Field {
	case "has_segment_effort":
		wantID := segmentID(c.Value, params)
		for _, e := range effortList {
			if toStringValue(e["segment_id"]) == wantID {
				return true
			}
		}
		return false
	case "segment_effort_rank":
		wantID := segmentID(c.Value, params)
		want, okWant := toFloatOK(params["rank"])
		if !okWant {
			return false
		}
		for _, e := range effortList {
			if toStringValue(e["segment_id"]) == wantID {
				return compareFloat(toFloat(e["rank"]), want, c.Op)
			}
		}
		return false
	case "segment_effort_time_s":
		wantID := segmentID(c.Value, params)
		want, okWant := toFloatOK(params["time_s"])
		if !okWant {
			return false
		}
		for _, e := range effortList {
			if toStringValue(e["segment_id"]) == wantID {
				return compareFloat(toFloat(e["elapsed_time_s"]), want, c.Op)
			}
		}
		return false
	}
	return false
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
	GearID     string `json:"gear_id"`
	TagID      string `json:"tag_id"`
	Visibility string `json:"visibility"`
	SportType  string `json:"sport_type"`
	SubType    string `json:"sub_type"`
	Template   string `json:"template"`
	Intensity  string `json:"intensity"`
	Indoor     bool   `json:"indoor"`
	Electric   bool   `json:"electric"`
	Virtual    bool   `json:"virtual"`
	Commute    bool   `json:"commute"`
	Field      string `json:"field"`
	Value      any    `json:"value"`
	URL        string `json:"url,omitempty"`
	ScheduleID string `json:"schedule_id,omitempty"`
}

func Apply(actions []Action) []ActivityChange {
	var changes []ActivityChange
	for _, a := range actions {
		var p actionParams
		if err := json.Unmarshal(a.Params, &p); err != nil {
			continue
		}
		switch a.Action {
		case "set_gear":
			if p.GearID != "" {
				changes = append(changes, ActivityChange{Field: "gear_id", Value: p.GearID})
			}
		case "add_tag":
			if p.TagID != "" {
				changes = append(changes, ActivityChange{Field: "add_tag", Value: p.TagID})
			}
		case "remove_tag":
			if p.TagID != "" {
				changes = append(changes, ActivityChange{Field: "remove_tag", Value: p.TagID})
			}
		case "set_visibility":
			if p.Visibility != "" {
				changes = append(changes, ActivityChange{Field: "visibility", Value: p.Visibility})
			}
		case "set_sport_type":
			if p.SportType != "" {
				changes = append(changes, ActivityChange{Field: "sport_tuple", Value: SportTupleChange{SportType: p.SportType, SubType: p.SubType}})
			}
		case "set_name":
			if p.Template != "" {
				changes = append(changes, ActivityChange{Field: "set_name_template", Value: p.Template})
			}
		case "set_intensity":
			if p.Intensity != "" {
				changes = append(changes, ActivityChange{Field: "intensity", Value: p.Intensity})
			}
		case "set_indoor":
			changes = append(changes, ActivityChange{Field: "is_indoor", Value: p.Indoor})
		case "set_electric":
			changes = append(changes, ActivityChange{Field: "is_electric", Value: p.Electric})
		case "set_virtual":
			changes = append(changes, ActivityChange{Field: "is_virtual", Value: p.Virtual})
		case "set_commute":
			changes = append(changes, ActivityChange{Field: "is_commute", Value: p.Commute})
		case "set_field":
			// Defense for rules stored before save-time validation: only
			// whitelisted columns with a strict bool value are written.
			if _, allowed := AllowedSetFieldBoolColumns[p.Field]; !allowed {
				continue
			}
			if b, isBool := p.Value.(bool); isBool {
				changes = append(changes, ActivityChange{Field: p.Field, Value: b})
			}
		case "notify":
			if p.Template != "" {
				changes = append(changes, ActivityChange{Field: "notify", Value: p.Template})
			}
		case "webhook":
			if p.URL != "" {
				changes = append(changes, ActivityChange{Field: "webhook", Value: p.URL})
			}
		case "run_task":
			// Value is the id of the owner's schedule to start.
			if p.ScheduleID != "" {
				changes = append(changes, ActivityChange{Field: "run_task", Value: p.ScheduleID})
			}
		}
	}
	return changes
}

// AllowedSetFieldBoolColumns lists the activity columns a set_field action may
// write. All of them are boolean columns.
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
		raw = toStringValue(v)
	}
	if strings.Count(raw, ",") != 1 {
		return 0, 0, false
	}
	parts := strings.SplitN(raw, ",", 2)
	lo, okLo := toFloatOK(parts[0])
	hi, okHi := toFloatOK(parts[1])
	if !okLo || !okHi {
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
