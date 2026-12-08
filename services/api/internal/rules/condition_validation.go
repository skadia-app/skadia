package rules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrInvalidConditionValue marks a numeric condition with a missing or
// non-finite value, or a geofence condition with invalid geometry.
var ErrInvalidConditionValue = errors.New("invalid condition value")

// ValidateConditionValuesJSON checks the numeric comparison values of the flat
// conditions, condition_groups[].conditions and
// branches[].condition_groups[].conditions. Only gt/lt/gte/lte and between are
// checked; other operators are unaffected. Geofence conditions are checked for
// valid geometry regardless of operator. Absent or null inputs are valid.
func ValidateConditionValuesJSON(conditions, conditionGroups, branches json.RawMessage) error {
	if raw, ok := presentJSON(conditions); ok {
		var list []Condition
		if err := json.Unmarshal(raw, &list); err != nil {
			return fmt.Errorf("%w: decode conditions: %v", ErrInvalidConditionValue, err)
		}
		if err := validateConditionList(list); err != nil {
			return err
		}
	}
	if raw, ok := presentJSON(conditionGroups); ok {
		var groups []ConditionGroup
		if err := json.Unmarshal(raw, &groups); err != nil {
			return fmt.Errorf("%w: decode condition_groups: %v", ErrInvalidConditionValue, err)
		}
		if err := validateConditionGroups(groups); err != nil {
			return err
		}
	}
	if raw, ok := presentJSON(branches); ok {
		var decoded []struct {
			ConditionGroups []ConditionGroup `json:"condition_groups"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return fmt.Errorf("%w: decode branches: %v", ErrInvalidConditionValue, err)
		}
		for _, b := range decoded {
			if err := validateConditionGroups(b.ConditionGroups); err != nil {
				return err
			}
		}
	}
	return nil
}

func presentJSON(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

func validateConditionGroups(groups []ConditionGroup) error {
	for _, g := range groups {
		if err := validateConditionList(g.Conditions); err != nil {
			return err
		}
	}
	return nil
}

func validateConditionList(list []Condition) error {
	for _, c := range list {
		if err := validateConditionValue(c); err != nil {
			return err
		}
	}
	return nil
}

func validateConditionValue(c Condition) error {
	if c.Field == "geofence" {
		return validateGeofenceValue(c.Value)
	}
	switch c.Op {
	case "gt", "lt", "gte", "lte", "between":
	default:
		return nil
	}
	value := c.Value
	switch c.Field {
	case "has_segment_effort":
		// Segment-identity conditions do not compare a number.
		return nil
	case "segment_effort_rank", "segment_effort_time_s":
		// The compared number lives inside the object value.
		key := "rank"
		if c.Field == "segment_effort_time_s" {
			key = "time_s"
		}
		params, _ := toStringMap(c.Value)
		value = params[key]
	}
	if c.Op == "between" {
		if _, _, ok := parseBetweenRange(value); !ok {
			return fmt.Errorf("%w: operator %q requires two finite numbers separated by one comma", ErrInvalidConditionValue, c.Op)
		}
		return nil
	}
	if _, ok := toFloatOK(value); !ok {
		return fmt.Errorf("%w: operator %q requires a finite number", ErrInvalidConditionValue, c.Op)
	}
	return nil
}

// validateGeofenceValue checks the geometry of a geofence condition value.
// Polygon shapes (except for dwell checks, which always use the circle) need a
// non-empty polygon; every other combination needs a valid circle as defined
// by parseGeofenceCircle. Dwell checks additionally need a valid min_dwell_s
// when present.
func validateGeofenceValue(value any) error {
	params, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: geofence value must be an object", ErrInvalidConditionValue)
	}
	check, _ := params["check"].(string)
	shape, _ := params["shape"].(string)
	if shape == "polygon" && check != "dwell" {
		polygon, _ := params["polygon"].(string)
		if strings.TrimSpace(polygon) == "" {
			return fmt.Errorf("%w: polygon geofence requires a polygon", ErrInvalidConditionValue)
		}
		return nil
	}
	if _, _, _, ok := parseGeofenceCircle(params); !ok {
		return fmt.Errorf("%w: circle geofence requires lat in [-90, 90], lon in [-180, 180] and radius_m > 0", ErrInvalidConditionValue)
	}
	if check == "dwell" {
		if _, ok := parseGeofenceMinDwell(params); !ok {
			return fmt.Errorf("%w: dwell geofence min_dwell_s must be a number >= 0", ErrInvalidConditionValue)
		}
	}
	return nil
}
