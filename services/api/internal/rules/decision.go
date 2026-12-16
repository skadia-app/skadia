package rules

import (
	"errors"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Decision deliberately has no public serialization contract: Actions may
// contain sensitive parameters. Consumers expose only redacted effects.
type Decision struct {
	Status      string
	BranchIndex int
	Actions     []Action `json:"-"`
	Suppressed  map[int]string
	Reason      string
}

// Decide takes an immutable projection, after the caller has resolved
// ConditionReferences and checked activation, ownership, age and trigger.
// Only an evaluated no_match allows system retraction.
func Decide(r model.AutomationRule, input map[string]any, allowExternal bool) Decision {
	d := Decision{Status: "invalid", BranchIndex: -1}
	p, err := parseRule(r, nil, true)
	if err != nil {
		if e, ok := errors.AsType[*ValidationError](err); ok {
			d.Reason = e.Code
			if e.Code == "legacy_time_of_day" {
				d.Status = "skipped"
			}
		}
		return d
	}
	branches := p.executable()
	if len(p.branches) == 0 && len(p.groups) == 0 && len(p.flat) == 0 {
		d.Status = "skipped"
		d.Reason = "system_sync"
		return d
	}
	blocked, valid := unavailableSources(input)
	if !valid || blocked["base"] || (blocked["totals"] && input["is_multisport_parent"] == true) || input["rule_pending_import"] == true {
		d.Status = "skipped"
		d.Reason = "source_unavailable"
		return d
	}
	data := input
	// A device value, including historical zero, wins in every phase. Without
	// one, later phases need an explicitly loaded computed value (or NULL).
	if raw, loaded := input["tss"]; loaded && raw == nil && p.trigger != importTrigger {
		data = maps.Clone(input)
		if value, ok := input["computed_tss"]; ok && !blocked["load"] && !blocked["totals"] {
			data["tss"] = value
		} else {
			delete(data, "tss")
		}
	}
	for _, b := range branches {
		for _, g := range b.Groups {
			for _, c := range g.Conditions {
				if !conditionAvailable(c, data, blocked, p.trigger) {
					d.Status = "skipped"
					d.Reason = "source_unavailable"
					return d
				}
			}
		}
	}
	d.Status = "no_match"
	for i, b := range branches {
		if b.Type != "else" && !EvaluateGroups(b.Groups, data) {
			continue
		}
		d.Status = "matched"
		if len(p.branches) > 0 {
			d.BranchIndex = i
		}
		d.Actions = b.Actions
		d.Suppressed = map[int]string{}
		for j, a := range b.Actions {
			if actionIndex[a.Action].External && (!allowExternal || p.trigger == manualTrigger) {
				d.Suppressed[j] = "external_suppressed"
			}
		}
		break
	}
	return d
}

func unavailableSources(data map[string]any) (map[string]bool, bool) {
	blocked := map[string]bool{}
	// Virtual activities can still have recorded locations and light periods.
	// Mask them for decisions and templates without changing stored failures.
	if data["is_virtual"] == true {
		blocked["light"], blocked["geo"], blocked["track"] = true, true, true
	}
	raw, ok := data["rule_unavailable_sources"]
	if !ok {
		return blocked, true
	}
	names, err := sportConditionListValues(raw)
	if err != nil {
		return nil, false
	}
	for _, name := range names {
		switch name {
		case "base", "gear", "tags", "track", "stream", "processing", "ascents", "stops", "intervals", "summits", "borders", "surfaces", "light", "recorder", "sensors", "laps", "segments", "weather", "load", "geo", "lift", "totals", "stage1":
			blocked[name] = true
		default:
			return nil, false
		}
	}
	return blocked, true
}

// A blocked weather source can still contain stale readings. Use the device
// instead, but never turn an unavailable minimum into a known NULL.
func effectiveMinimum(data map[string]any, weatherBlocked bool) (any, bool) {
	weather, weatherLoaded := data["weather_temp_min_c"]
	sensor, sensorLoaded := data["min_temperature_c"]
	if !weatherBlocked && weather != nil {
		return weather, true
	}
	if sensor != nil {
		return sensor, true
	}
	return nil, !weatherBlocked && weatherLoaded && sensorLoaded
}

func conditionAvailable(c Condition, data map[string]any, blocked map[string]bool, trigger string) bool {
	f := fieldIndex[c.Field]
	if c.Field == "effective_min_temp_c" {
		raw, loaded := effectiveMinimum(data, blocked["weather"])
		if raw == nil {
			return loaded
		}
		_, ok := toFloatOK(raw)
		return ok
	}
	if blocked[f.Source] || (blocked["totals"] && dependsOnTotals(f.Field)) {
		return false
	}
	if f.Source == "tags" && (trigger == importTrigger || blocked["weather"]) {
		if data["rule_weather_tags_unknown"] == true {
			return false
		}
		weatherIDs, _ := data["rule_weather_tag_ids"].([]string)
		values, err := sportConditionListValues(c.Value)
		if id, ok := c.Value.(string); ok {
			values = []string{id}
		} else if err != nil {
			return false
		}
		for _, value := range values {
			if slices.ContainsFunc(weatherIDs, func(id string) bool { return strings.EqualFold(id, value) }) {
				return false
			}
		}
	}
	switch c.Field {
	case "geofence":
		params, _ := toStringMap(c.Value)
		if spec, ok := parseGeofenceTrackSpec(params); ok {
			_, ok = data[spec.Key].(bool)
			return ok
		}
		point := "start"
		if params["check"] == "end" {
			point = "end"
		}
		for _, suffix := range []string{"_lat", "_lon"} {
			raw, ok := data[point+suffix]
			if !ok {
				return false
			}
			if raw != nil {
				if _, ok := toFloatOK(raw); !ok {
					return false
				}
			}
		}
		return true
	case "sport_tuple", "sport_environment", "sport_equipment_family", "sport_movement_family":
		_, loaded := data["sub_type"]
		if !loaded || !knownSport(data) {
			return false
		}
		if c.Field == "sport_tuple" {
			tuples, _ := parseSportTupleConditionValues(c.Value, "")
			for _, t := range tuples {
				for k := range t.Modifiers {
					if _, ok := data[k].(bool); !ok {
						return false
					}
				}
			}
		}
		return true
	case "has_segment_effort", "segment_effort_rank", "segment_effort_time_s":
		_, valid := segmentEfforts(data["segment_efforts"], c.Field)
		return valid
	case "has_tag", "tags", "time_of_day", "has_sensor_type", "sensor_device_ids":
		values, err := sportConditionListValues(data[f.Inputs[0]])
		if err != nil || c.Field != "time_of_day" {
			return err == nil
		}
		return validLightPeriods(values)
	case "season":
		_, ok := seasonOf(data["month"], data["start_lat"])
		return ok
	}
	raw, loaded := data[f.Inputs[0]]
	if !loaded || raw == nil {
		return loaded && f.Nullable
	}
	if f.InputType == "number" || f.Field == "has_lift" {
		_, ok := toFloatOK(raw)
		return ok
	}
	if f.InputType == "bool" {
		_, ok := raw.(bool)
		return ok
	}
	if f.Field == "weekday" || f.Field == "month" {
		return slices.Contains(f.Options, toStringValue(raw))
	}
	_, ok := raw.(string)
	return ok
}

func knownSport(data map[string]any) bool {
	sportType := sport.CanonicalSportTypeID(toStringValue(data["sport_type"]))
	_, ok := sport.EffectiveTraitsForTuple(sportType, activitySubTypeValue(data))
	return ok
}

func evalCondition(c Condition, activity map[string]any) bool {
	f, registered := fieldIndex[c.Field]
	if !registered {
		return false
	}
	if c.Field == "geofence" {
		return evalGeofence(c, activity)
	}
	if c.Field == "sport_tuple" || isSportTraitConditionField(c.Field) {
		if !knownSport(activity) {
			return false
		}
		if c.Op != "in" && c.Op != "not_in" {
			return false
		}
		negative := c.Op == "not_in"
		c.Op = "in"
		if c.Field == "sport_tuple" {
			return ValidateSportTupleCondition(c, "") == nil && (evalSportTupleIn(c, activity) != negative)
		}
		return ValidateSportTraitCondition(c, "") == nil && (evalSportTraitIn(c, activity) != negative)
	}
	if f.Reference == "segment" {
		return matchSegment(c, activity)
	}
	if c.Field == "has_tag" || c.Field == "tags" || c.Field == "time_of_day" || c.Field == "has_sensor_type" || c.Field == "sensor_device_ids" {
		return matchList(c, activity[f.Inputs[0]])
	}
	value, ok := activity[f.Inputs[0]]
	if c.Field == "effective_min_temp_c" {
		blocked, valid := unavailableSources(activity)
		if !valid || blocked["base"] {
			return false
		}
		value, ok = effectiveMinimum(activity, blocked["weather"])
	}
	if !ok {
		return false
	}
	if c.Op == "is_null" || c.Op == "is_not_null" {
		return f.Nullable && ((value == nil) == (c.Op == "is_null"))
	}
	if value == nil {
		return c.Field == "gear_id" && (c.Op == "neq" || c.Op == "not_in")
	}
	switch {
	case c.Field == "season":
		value, ok = seasonOf(value, activity["start_lat"])
		if !ok {
			return false
		}
	case c.Field == "has_lift":
		count, valid := toFloatOK(value)
		if !valid {
			return false
		}
		value = count > 0
	case f.Unit == "pace":
		speed, valid := toFloatOK(value)
		if !valid || speed <= 0 {
			return false
		}
		pace := (1000.0 / 60) / speed
		if !isFinite(pace) {
			return false
		}
		if c.Op == "eq" || c.Op == "neq" {
			want, valid := toFloatOK(c.Value)
			return valid && ((math.Abs(pace-want) < 0.01) == (c.Op == "eq"))
		}
		value = pace
	case f.InputType == "number" && (c.Op == "eq" || c.Op == "neq"):
		have, okHave := toFloatOK(value)
		want, okWant := toFloatOK(c.Value)
		return okHave && okWant && ((have == want) == (c.Op == "eq"))
	case f.Reference != "" || c.Field == "source":
		value = strings.ToLower(toStringValue(value))
	}
	return compareScalar(c, value)
}

func seasonOf(value, startLat any) (string, bool) {
	month, ok := toFloatOK(value)
	if !ok || month < 1 || month > 12 || math.Trunc(month) != month {
		return "", false
	}
	idx := (int(month) % 12) / 3
	if lat, ok := toFloatOK(startLat); ok && lat < 0 {
		idx = (idx + 2) % 4
	}
	return []string{"winter", "spring", "summer", "autumn"}[idx], true
}

func validLightPeriods(values []string) bool {
	for _, period := range values {
		if !slices.Contains(fieldIndex["time_of_day"].Options, period) {
			return false
		}
	}
	return len(values) > 0
}

func matchList(c Condition, raw any) bool {
	have, err := sportConditionListValues(raw)
	if err != nil || c.Field == "time_of_day" && !validLightPeriods(have) {
		return false
	}
	wants, err := sportConditionListValues(c.Value)
	if s, ok := c.Value.(string); ok {
		wants = []string{s}
	} else if err != nil {
		return false
	}
	if len(wants) == 0 {
		return false
	}
	caseInsensitiveRef := fieldIndex[c.Field].Reference != ""
	present := map[string]bool{}
	for _, v := range have {
		if caseInsensitiveRef {
			v = strings.ToLower(v)
		}
		present[v] = true
	}
	anyMatch, all := false, true
	for _, v := range wants {
		if caseInsensitiveRef {
			v = strings.ToLower(v)
		}
		if c.Field == "time_of_day" && !slices.Contains(fieldIndex[c.Field].Options, v) {
			return false
		}
		if strings.TrimSpace(v) == "" {
			return false
		}
		anyMatch = anyMatch || present[v]
		all = all && present[v]
	}
	switch c.Op {
	case "eq", "in", "contains":
		return anyMatch
	case "neq", "not_in", "not_contains":
		return !anyMatch
	case "contains_all":
		return all
	}
	return false
}

func segmentEfforts(raw any, field string) ([]map[string]any, bool) {
	var rows []map[string]any
	switch values := raw.(type) {
	case []map[string]any:
		rows = values
	case []any:
		for _, row := range values {
			m, ok := row.(map[string]any)
			if !ok {
				return nil, false
			}
			rows = append(rows, m)
		}
	default:
		return nil, false
	}
	for _, row := range rows {
		id, _ := row["segment_id"].(string)
		if !isCanonicalUUID(id) {
			return nil, false
		}
		if field == "has_segment_effort" {
			continue
		}
		key := "rank"
		if field == "segment_effort_time_s" {
			key = "elapsed_time_s"
		}
		if _, ok := toFloatOK(row[key]); !ok {
			return nil, false
		}
	}
	return rows, true
}

func matchSegment(c Condition, data map[string]any) bool {
	rows, valid := segmentEfforts(data["segment_efforts"], c.Field)
	if !valid {
		return false
	}
	params, _ := toStringMap(c.Value)
	id := segmentID(c.Value, params)
	if !isCanonicalUUID(id) {
		return false
	}
	for _, row := range rows {
		if !strings.EqualFold(row["segment_id"].(string), id) {
			continue
		}
		if c.Field == "has_segment_effort" {
			return c.Op == "eq"
		}
		key, source := "rank", "rank"
		if c.Field == "segment_effort_time_s" {
			key, source = "time_s", "elapsed_time_s"
		}
		want, ok := toFloatOK(params[key])
		if ok && want > 0 && math.Trunc(want) == want && compareFloat(toFloat(row[source]), want, c.Op) {
			return true
		}
	}
	return c.Field == "has_segment_effort" && c.Op == "neq"
}

// TemplateInput shares the trigger and availability contract with the matcher.
// Internal projection fields and derived data from a previous import are
// never exposed to name templates or notification text.
func TemplateInput(trigger string, input map[string]any) map[string]any {
	out := map[string]any{}
	blocked, valid := unavailableSources(input)
	if !valid || blocked["base"] || (blocked["totals"] && input["is_multisport_parent"] == true) || input["rule_pending_import"] == true {
		return out
	}
	for _, f := range Fields {
		if !slices.Contains(f.Triggers, trigger) || blocked[f.Source] || (blocked["totals"] && dependsOnTotals(f.Field)) {
			continue
		}
		v, ok := input[f.Field]
		if !ok {
			continue
		}
		if f.Field == "tss" && v == nil && trigger != importTrigger && !blocked["load"] && !blocked["totals"] {
			v = input["computed_tss"]
		}
		switch v.(type) {
		case []map[string]any, map[string]any, []any, []string:
			continue
		}
		out[f.Field] = v
	}
	out["started_at"] = input["started_at"]
	return out
}

func dependsOnTotals(field string) bool {
	switch field {
	case "net_ascent_m", "net_descent_m", "net_distance_m", "trimp", "computed_tss":
		return true
	}
	return false
}
