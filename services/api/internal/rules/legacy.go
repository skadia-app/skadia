package rules

import (
	"encoding/json"
	"math"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// LegacyDecision simulates the former manual apply for read-only comparison.
// It intentionally omits NULLs and empty lists and ignores flat OR logic.
func LegacyDecision(r model.AutomationRule, input map[string]any) Decision {
	return LegacyDecisionWithTagNames(r, input, nil)
}

// LegacyDecisionWithTagNames resolves tag IDs to the names used by the former
// matcher. Unknown references and literal names keep their original value.
func LegacyDecisionWithTagNames(r model.AutomationRule, input map[string]any, tagNamesByLowerID map[string]string) Decision {
	data := make(map[string]any, len(input))
	for k, v := range input {
		if v == nil || k == "computed_tss" || strings.HasPrefix(k, "rule_") {
			continue
		}
		switch list := v.(type) {
		case []string:
			if len(list) == 0 {
				continue
			}
		case []any:
			if len(list) == 0 {
				continue
			}
		case []map[string]any:
			if len(list) == 0 {
				continue
			}
		}
		data[k] = v
	}
	d := Decision{Status: "no_match", BranchIndex: -1}
	var actions []Action
	if json.Unmarshal(r.Actions, &actions) != nil {
		d.Status = "invalid"
		return d
	}
	if r.HasBranches() {
		branches := ParseBranches(r.Branches)
		if branches == nil {
			d.Status = "invalid"
			return d
		}
		for i, b := range branches {
			if (b.Type == "else" && i > 0) || (b.Type != "else" && legacyGroups(b.ConditionGroups, data, tagNamesByLowerID)) {
				d.Status = "matched"
				d.BranchIndex = i
				if json.Unmarshal(b.Actions, &actions) != nil {
					actions = nil
				}
				break
			}
		}
	} else {
		var groups []ConditionGroup
		if len(r.ConditionGroups) == 0 || string(r.ConditionGroups) == "null" || json.Unmarshal(r.ConditionGroups, &groups) != nil {
			var conditions []Condition
			if json.Unmarshal(r.Conditions, &conditions) != nil || len(conditions) == 0 {
				return d
			}
			groups = []ConditionGroup{{Conditions: conditions}}
		}
		if legacyGroups(groups, data, tagNamesByLowerID) {
			d.Status = "matched"
		}
	}
	if d.Status != "matched" {
		return d
	}
	d.Actions = actions
	d.Suppressed = map[int]string{}
	for i, a := range actions {
		switch a.Action {
		case "webhook", "run_task":
			d.Suppressed[i] = "manual_apply"
		case "set_indoor", "set_electric", "set_virtual", "set_commute":
			// The old applier read only the named bool. A value alias was ignored.
			var params map[string]any
			if json.Unmarshal(a.Params, &params) != nil {
				continue
			}
			name := strings.TrimPrefix(a.Action, "set_")
			value, _ := params[name].(bool)
			d.Actions[i].Params, _ = json.Marshal(map[string]bool{name: value})
		}
	}
	return d
}

func legacyGroups(groups []ConditionGroup, data map[string]any, tagNamesByLowerID map[string]string) bool {
	if len(groups) == 0 {
		return false
	}
	for _, g := range groups {
		if len(g.Conditions) == 0 {
			continue
		}
		anyMatch := g.Logic == "or"
		matched := !anyMatch
		for _, c := range g.Conditions {
			if legacyCondition(c, data, tagNamesByLowerID) == anyMatch {
				matched = anyMatch
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func legacyCondition(c Condition, activity map[string]any, tagNamesByLowerID map[string]string) bool {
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
		return legacyPace(c, activity)
	}
	if c.Field == "season" {
		return legacySeason(c, activity)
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
	if c.Field == "has_tag" || c.Field == "tags" {
		if id, ok := c.Value.(string); ok && len(tagNamesByLowerID) > 0 {
			if name := tagNamesByLowerID[strings.ToLower(strings.TrimSpace(id))]; name != "" {
				c.Value = name
			}
		}
		if c.Field == "has_tag" {
			return legacyHasTag(c, activity)
		}
		return legacyArrayContains(c, activity)
	}
	if c.Field == "has_segment_effort" || c.Field == "segment_effort_rank" || c.Field == "segment_effort_time_s" {
		return legacySegment(c, activity)
	}
	if c.Field == "time_of_day" || c.Field == "has_sensor_type" || c.Field == "sensor_device_ids" {
		return legacyArrayContains(c, activity)
	}

	val, ok := activity[c.Field]
	return ok && compareScalar(c, val)
}

func legacyPace(c Condition, activity map[string]any) bool {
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

func legacySeason(c Condition, activity map[string]any) bool {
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

func legacyHasTag(c Condition, activity map[string]any) bool {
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

func legacyArrayContains(c Condition, activity map[string]any) bool {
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

func legacySegment(c Condition, activity map[string]any) bool {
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
