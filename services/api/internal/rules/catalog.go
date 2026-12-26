package rules

import (
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// FieldDefinition describes the wire operand separately from the input needed
// to evaluate it. A missing input is unavailable, even for nullable fields.
type FieldDefinition struct {
	Field      string            `json:"field"`
	Label      string            `json:"label"`
	Category   string            `json:"category"`
	SourceType string            `json:"sourceType"`
	InputType  string            `json:"inputType"`
	Unit       string            `json:"unit,omitempty"`
	Operators  []string          `json:"operators"`
	ValueTypes map[string]string `json:"valueTypes"`
	Options    []string          `json:"options"`
	Resolver   string            `json:"resolver"`
	Triggers   []string          `json:"triggers"`
	Phase      string            `json:"phase"`
	Reference  string            `json:"reference"`
	Source     string            `json:"source"`
	Inputs     []string          `json:"inputs"`
	Nullable   bool              `json:"nullable"`
}

type ActionDefinition struct {
	Action    string   `json:"action"`
	Label     string   `json:"label"`
	Params    []string `json:"params"`
	Triggers  []string `json:"triggers"`
	Reference string   `json:"reference"`
	External  bool     `json:"external"`
}

const (
	importTrigger     = "on_import"
	enrichmentTrigger = "on_enrichment_complete"
	manualTrigger     = "on_manual_apply"
	gearTrigger       = "on_gear_usage_update"
)

var (
	activityTriggers = []string{importTrigger, enrichmentTrigger, manualTrigger}
	Triggers         = []string{importTrigger, enrichmentTrigger, manualTrigger, gearTrigger}
	Fields           = buildFields()
	Actions          = buildActions()
	fieldIndex       = indexBy(Fields, func(f FieldDefinition) string { return f.Field })
	actionIndex      = indexBy(Actions, func(a ActionDefinition) string { return a.Action })
)

func indexBy[T any](items []T, key func(T) string) map[string]T {
	index := make(map[string]T, len(items))
	for _, item := range items {
		index[key(item)] = item
	}
	return index
}

func buildActions() []ActionDefinition {
	var actions []ActionDefinition
	add := func(name, params, reference string, external bool) {
		triggers := activityTriggers
		if external {
			triggers = []string{importTrigger, enrichmentTrigger}
			if name != "run_task" {
				triggers = append(triggers, gearTrigger)
			}
		}
		actions = append(actions, ActionDefinition{Action: name, Label: name, Params: strings.Fields(params), Triggers: triggers, Reference: reference, External: external})
	}
	add("set_gear", "gear_id", "gear", false)
	add("add_tag", "tag_id", "tag", false)
	add("remove_tag", "tag_id", "tag", false)
	add("set_visibility", "visibility", "", false)
	add("set_sport_type", "sport_type sub_type", "", false)
	add("set_name", "template", "", false)
	add("prepend_title", "template overwrite_manual", "", false)
	add("append_title", "template overwrite_manual", "", false)
	add("set_description", "template only_if_empty", "", false)
	add("set_intensity", "intensity", "", false)
	for _, m := range systemModifiers() {
		add(m.Action, m.Param+" value", "", false)
	}
	add("set_field", "field value", "", false)
	add("set_counting", "areas counts", "", false)
	add("notify", "template", "", true)
	add("webhook", "url", "", true)
	add("run_task", "schedule_id", "schedule", true)
	return actions
}

func buildFields() []FieldDefinition {
	var fields []FieldDefinition
	add := func(category, kind, unit, source, names string) {
		for name := range strings.FieldsSeq(names) {
			f := FieldDefinition{Field: name, Label: name, Category: category, InputType: kind, Unit: unit, Source: source, Inputs: []string{name}, Options: []string{}, Triggers: activityTriggers}
			switch source {
			case "geo", "summits", "borders", "surfaces", "ascents", "stops", "intervals", "lift", "weather", "segments", "laps", "load":
				f.Triggers = activityTriggers[1:]
			case "gear":
				f.Triggers = []string{gearTrigger}
			}
			switch kind {
			case "number":
				f.Operators = strings.Fields("gt lt gte lte eq neq between")
				f.Nullable = true
			case "bool":
				f.Operators = strings.Fields("eq neq")
			case "text":
				f.Operators = strings.Fields("eq neq contains not_contains starts_with ends_with")
				f.Nullable = true
			case "enum":
				f.Operators = strings.Fields("eq neq in not_in")
			case "tag", "segment":
				f.Operators = strings.Fields("eq neq")
			case "geofence":
				f.Operators = []string{"eq"}
			case "sportTupleList":
				f.Operators = []string{"in", "not_in"}
			}
			switch name {
			case "sport_type":
				f.Resolver = "sports"
			case "sub_type":
				f.Resolver = "subtypes"
				f.Nullable = true
			case "sport_tuple", "sport_environment", "sport_equipment_family", "sport_movement_family":
				f.Inputs = []string{"sport_type", "sub_type"}
				f.Resolver = name
				f.Operators = []string{"in", "not_in"}
			case "source":
				f.Options = strings.Fields("garmin wahoo strava komoot endomondo osmtracker manual")
			case "file_format":
				f.Options = strings.Fields("fit gpx tcx manual")
				f.Nullable = true
			case "intensity":
				f.Options = strings.Fields("locker moderat aerob schwellenbereich hochintensiv")
				f.Nullable = true
			case "weekday":
				f.Options = strings.Fields("1 2 3 4 5 6 0")
			case "month":
				f.Options = strings.Fields("1 2 3 4 5 6 7 8 9 10 11 12")
			case "season":
				f.Options = strings.Fields("spring summer autumn winter")
				f.Inputs = []string{"month", "start_lat"}
			case "time_of_day":
				f.Options = strings.Fields("nacht astronomische-daemmerung nautische-daemmerung buergerliche-daemmerung goldene-stunde tag")
				f.Operators = append(f.Operators, "contains", "not_contains")
			case "avg_pace_min_km":
				f.Inputs = []string{"avg_speed_ms"}
			case "max_pace_min_km":
				f.Inputs = []string{"min_speed_ms"}
			case "min_pace_min_km":
				f.Inputs = []string{"max_speed_ms"}
			case "tss":
				f.Inputs = []string{"tss", "computed_tss"}
			case "effective_min_temp_c":
				f.Inputs = []string{"weather_temp_min_c", "min_temperature_c"}
			case "weather_condition":
				f.Options = []string{"klar", "überwiegend klar", "teilweise bewölkt", "bedeckt", "unbekannt", "Nebel", "Nieselregen", "gefrierender Nieselregen", "Regen", "gefrierender Regen", "Schneefall", "Schneegriesel", "Regenschauer", "Schneeschauer", "Gewitter", "Gewitter mit leichtem Hagel", "Gewitter mit starkem Hagel"}
			case "geofence":
				f.Inputs = strings.Fields("start_lat start_lon end_lat end_lon")
			case "gear_id":
				f.Reference = "gear"
				f.Resolver = "gear"
				f.Operators = []string{"eq", "neq", "in", "not_in"}
				f.Triggers = Triggers
				f.Nullable = true
			case "has_tag":
				f.Operators = []string{"eq", "neq", "in", "not_in"}
				f.Inputs = []string{"tag_ids"}
				f.Reference = "tag"
				f.Resolver = "tags"
			case "tags":
				f.Inputs = []string{"tag_ids"}
				f.Operators = []string{"contains", "not_contains", "contains_all"}
				f.Reference = "tag"
				f.Resolver = "tags"
			case "visibility":
				f.Options = slices.Clone(model.ActivityVisibilityLevels)
			case "has_lift":
				f.Inputs = []string{"lift_count"}
				f.Nullable = true
			case "has_segment_effort", "segment_effort_rank", "segment_effort_time_s":
				f.Reference = "segment"
				f.Resolver = "segments"
				f.Inputs = []string{"segment_efforts"}
				if name != "has_segment_effort" {
					f.Operators = strings.Fields("eq lt lte gt gte")
				}
			case "recording_device_id":
				f.Reference = "device"
				f.Resolver = "devices"
				f.Nullable = true
			case "has_sensor_type", "sensor_device_ids":
				f.Operators = strings.Fields("contains contains_all not_contains")
				if name == "sensor_device_ids" {
					f.Reference = "device"
					f.Resolver = "devices"
				} else {
					f.Options = strings.Fields("heart_rate bike_power bike_cadence bike_speed bike_speed_cadence stride_speed_distance bike_radar shifting env_sensor muscle_oxygen")
				}
			case "swim_stroke":
				f.Options = strings.Fields("freestyle backstroke breaststroke butterfly mixed")
				f.Nullable = true
			case "photo_count", "detected_lap_count", "climb_count", "summit_count", "border_crossing_count", "stop_count", "interval_count":
				f.Nullable = false
			}
			if source == "gear" && name != "gear_id" {
				f.Nullable = false
			}
			if f.Nullable {
				f.Operators = append(f.Operators, "is_null", "is_not_null")
			}
			f.SourceType = "string"
			switch f.Field {
			case "time_of_day", "has_sensor_type", "sensor_device_ids", "tags", "has_tag":
				f.SourceType = "list"
			case "geofence":
				f.SourceType = "geometry"
			case "segment_effort_rank", "segment_effort_time_s", "has_segment_effort":
				f.SourceType = "efforts"
			case "weekday", "month", "season", "has_lift":
				f.SourceType = "number"
			case "sport_tuple", "sport_environment", "sport_equipment_family", "sport_movement_family":
				f.SourceType = "sportTuple"
			default:
				if kind == "number" || kind == "bool" {
					f.SourceType = kind
				}
			}
			f.Phase = f.Triggers[0]
			f.ValueTypes = map[string]string{}
			for _, op := range f.Operators {
				f.ValueTypes[op] = operandType(f, op)
			}
			fields = append(fields, f)
		}
	}
	add("title", "text", "", "base", "title")
	add("description", "text", "", "base", "description")
	add("sport", "enum", "", "base", "sport_type")
	add("sport", "sportTupleList", "", "base", "sport_tuple")
	add("sport", "text", "", "base", "sub_type")
	for _, p := range sport.RuleTraitProjections() {
		add("taxonomy", "enum", "", "base", p.Field)
	}
	add("modifiers", "bool", "", "base", strings.Join(RulesApplicableModifierKeys, " "))
	add("activity", "enum", "", "base", "source")
	add("activity", "enum", "", "stage1", "intensity")
	add("activity", "bool", "", "base", "has_gps")
	add("activity", "number", "", "laps", "detected_lap_count")
	add("time", "number", "seconds", "base", "elapsed_time_s")
	add("time", "number", "seconds", "totals", "moving_time_s")
	add("time", "number", "percent", "totals", "moving_ratio")
	add("time", "enum", "", "base", "weekday month season")
	add("time", "number", "", "base", "local_start_hour")
	add("time", "bool", "", "base", "is_weekend")
	add("time", "enum", "", "light", "time_of_day")
	add("time", "number", "degrees", "light", "sun_elevation")
	add("distance", "number", "distance", "totals", "distance_m")
	add("distance", "number", "distance", "track", "start_end_distance_m")
	add("speed", "number", "speed", "totals", "avg_speed_ms max_speed_ms min_speed_ms")
	add("pace", "number", "pace", "totals", "avg_pace_min_km min_pace_min_km max_pace_min_km")
	add("elevation", "number", "length", "totals", "elevation_gain_m elevation_loss_m")
	add("elevation", "number", "length_per_distance", "totals", "elevation_gain_per_km")
	add("elevation", "number", "length", "base", "max_elevation_m min_elevation_m")
	add("elevation", "number", "", "ascents", "climb_count climb_category_max")
	add("heartrate", "number", "bpm", "base", "avg_heart_rate max_heart_rate min_heart_rate")
	add("heartrate", "bool", "", "base", "has_heart_rate")
	add("cadence", "number", "rpm", "base", "avg_cadence max_cadence")
	add("power", "number", "watts", "base", "avg_power_w max_power_w min_power_w normalized_power_w")
	add("power", "bool", "", "base", "has_power")
	add("power", "number", "", "base", "tss")
	add("power", "number", "", "load", "trimp")
	add("sensor_temp", "number", "temperature", "base", "avg_temperature_c min_temperature_c max_temperature_c")
	add("weather", "number", "temperature", "weather", "weather_temp_c weather_temp_min_c weather_temp_max_c")
	add("weather", "number", "temperature", "weather", "effective_min_temp_c")
	add("weather", "text", "", "weather", "weather_condition")
	add("weather", "number", "percent", "weather", "weather_humidity")
	add("weather", "number", "speed", "weather", "weather_wind_speed_ms weather_wind_gusts_ms")
	add("location", "text", "", "geo", "start_city start_state start_country start_country_code end_city")
	add("location", "geofence", "", "track", "geofence")
	add("gear", "enum", "", "gear", "gear_id")
	add("gear", "number", "distance", "gear", "gear_total_distance_m")
	add("gear", "number", "seconds", "gear", "gear_total_moving_time_s gear_total_time_s")
	add("gear", "number", "length", "gear", "gear_total_elevation_gain_m gear_total_elevation_loss_m")
	add("gear", "number", "", "gear", "gear_total_activities")
	add("tags", "tag", "", "tags", "has_tag")
	add("tags", "tag", "", "tags", "tags")
	add("media", "number", "", "base", "photo_count")
	add("visibility", "enum", "", "base", "visibility")
	add("visibility", "bool", "", "base", "hide_map")
	add("lift", "bool", "", "lift", "has_lift")
	add("lift", "number", "", "lift", "lift_count")
	add("lift", "number", "length", "lift", "lift_ascent_m lift_descent_m")
	add("lift", "number", "distance", "lift", "lift_distance_m")
	add("lift", "number", "seconds", "lift", "lift_duration_s")
	add("lift", "number", "length", "lift", "net_ascent_m net_descent_m")
	add("lift", "number", "distance", "lift", "net_distance_m")
	add("segments", "segment", "", "segments", "has_segment_effort segment_effort_rank segment_effort_time_s")
	add("device", "enum", "", "recorder", "recording_device_id")
	add("device", "text", "", "recorder", "recording_device_product_name recording_device_manufacturer")
	add("device", "enum", "", "sensors", "has_sensor_type sensor_device_ids")
	add("device", "enum", "", "base", "file_format")
	add("recording", "bool", "", "base", "is_group_primary is_group_secondary is_fused")
	add("enrichment", "bool", "", "summits", "has_summit")
	add("enrichment", "number", "", "summits", "summit_count")
	add("enrichment", "bool", "", "summits", "has_pass")
	add("enrichment", "number", "", "borders", "border_crossing_count")
	add("enrichment", "bool", "", "stops", "has_gastronomy_stop")
	add("enrichment", "number", "", "stops", "stop_count")
	add("enrichment", "bool", "", "base", "commute_detected")
	add("enrichment", "bool", "", "intervals", "has_structured_intervals")
	add("enrichment", "number", "", "intervals", "interval_count")
	add("enrichment", "bool", "", "ascents", "has_hc_climb")
	add("surface", "number", "percent", "surfaces", "surface_paved_pct surface_gravel_pct surface_trail_pct surface_unknown_pct")
	add("swimming", "enum", "", "base", "swim_stroke")
	add("swimming", "number", "length", "base", "pool_length_m")
	add("swimming", "number", "", "base", "num_active_lengths")
	add("diving", "number", "length", "base", "max_depth_m avg_depth_m")
	add("diving", "number", "percent", "base", "end_cns_pct")
	add("mtb", "number", "", "base", "jump_count total_grit avg_flow")
	add("ebike", "number", "watts", "base", "avg_lev_motor_power_w")
	add("ebike", "number", "percent", "base", "lev_battery_consumption_pct")
	add("multisport", "bool", "", "base", "is_multisport_child is_multisport_parent")
	add("training", "number", "", "base", "aerobic_training_effect anaerobic_training_effect")
	add("training", "number", "percent", "stage1", "aerobic_decoupling")
	add("training", "number", "", "stage1", "variability_index efficiency_factor")
	add("training", "number", "", "base", "intensity_factor")
	add("training", "number", "", "base", "workout_rpe workout_feel")
	return fields
}

func operandType(f FieldDefinition, op string) string {
	switch op {
	case "is_null", "is_not_null":
		return "none"
	case "between":
		return "range"
	}
	switch f.Field {
	case "sport_tuple":
		return "tupleList"
	case "segment_effort_rank":
		return "rank"
	case "segment_effort_time_s":
		return "time"
	case "has_sensor_type", "sensor_device_ids":
		return "list"
	case "time_of_day":
		if op == "contains" || op == "not_contains" {
			return "list"
		}
	case "geofence":
		return "geofence"
	}
	if op == "in" || op == "not_in" || op == "contains_all" {
		return "list"
	}
	if f.InputType == "number" || f.InputType == "bool" {
		return f.InputType
	}
	return "string"
}
