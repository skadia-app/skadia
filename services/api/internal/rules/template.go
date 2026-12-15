package rules

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// TemplateOptions defaults to German, metric units and a single-line title.
type TemplateOptions struct {
	Locale, Units string
	Multiline     bool
}

// This is an explicit selection of scalar activity measurements and labels.
// New condition fields, identifiers, private notes and structured data are
// never made available to a template implicitly.
var templateScalarsV2 = strings.Fields(`
	title sport_type sub_type gear_name highest_summit
	start_city end_city start_country start_country_code start_state
	distance_m elevation_gain_m moving_time_s avg_temperature_c weather_temp_c weather_condition tss
	source intensity has_gps is_electric is_indoor is_virtual is_commute
	detected_lap_count elapsed_time_s month sun_elevation start_end_distance_m
	avg_speed_ms max_speed_ms min_speed_ms elevation_loss_m max_elevation_m min_elevation_m
	climb_count climb_category_max avg_heart_rate max_heart_rate min_heart_rate avg_cadence max_cadence
	avg_power_w max_power_w min_power_w normalized_power_w trimp min_temperature_c max_temperature_c
	weather_temp_min_c weather_temp_max_c weather_humidity weather_wind_speed_ms weather_wind_gusts_ms
	photo_count has_lift lift_count lift_ascent_m lift_descent_m lift_distance_m lift_duration_s
	net_ascent_m net_descent_m net_distance_m has_summit summit_count has_pass border_crossing_count
	has_gastronomy_stop stop_count has_structured_intervals interval_count has_hc_climb
	surface_paved_pct surface_gravel_pct surface_trail_pct surface_unknown_pct
	swim_stroke pool_length_m num_active_lengths max_depth_m avg_depth_m end_cns_pct
	jump_count total_grit avg_flow avg_lev_motor_power_w lev_battery_consumption_pct
	is_multisport_child is_multisport_parent aerobic_training_effect anaerobic_training_effect
	aerobic_decoupling variability_index efficiency_factor intensity_factor workout_rpe workout_feel
`)

// The timestamp and zone are renderer inputs only. Gear and summit names
// are independent of any condition or reference ID in the catalog.
var templateSourcesV2 = func() map[string]string {
	sources := map[string]string{"gear_name": "base", "highest_summit": "summits"}
	for _, name := range templateScalarsV2 {
		if f, ok := fieldIndex[name]; ok {
			sources[name] = f.Source
		}
	}
	return sources
}()

// BuildTemplateContext projects one activity for its current trigger. A
// blocked source may still have stale values in the activity projection.
func BuildTemplateContext(trigger string, input map[string]any) map[string]any {
	out := map[string]any{}
	blocked, valid := unavailableSources(input)
	if !slices.Contains(activityTriggers, trigger) || !valid || blocked["base"] || input["rule_pending_import"] == true || (blocked["totals"] && input["is_multisport_parent"] == true) {
		return out
	}
	if start, ok := input["started_at"].(time.Time); ok {
		out["started_at"] = start
	}
	if zone, ok := input["timezone"].(string); ok {
		out["timezone"] = zone
	}
	for name, source := range templateSourcesV2 {
		value := input[name]
		if value == nil || blocked[source] || (blocked["totals"] && dependsOnTotals(name)) {
			continue
		}
		if f, ok := fieldIndex[name]; ok && !slices.Contains(f.Triggers, trigger) {
			continue
		}
		if name == "highest_summit" && trigger == importTrigger {
			continue
		}
		if isTemplateScalar(value) {
			out[name] = value
		}
	}
	if input["tss"] == nil && trigger != importTrigger && !blocked["load"] && !blocked["totals"] {
		if v := input["computed_tss"]; isTemplateScalar(v) {
			out["tss"] = v
		}
	}
	return out
}

func isTemplateScalar(v any) bool {
	switch v.(type) {
	case string, bool:
		return true
	}
	_, ok := toFloatOK(v)
	return ok
}

var emptyTemplateParens = regexp.MustCompile(`\( *\)`)

func cleanTemplateLine(line string) string {
	line = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, line)
	return strings.Join(strings.Fields(emptyTemplateParens.ReplaceAllString(line, "")), " ")
}

func limitTemplate(text string, limit int) string {
	for i := range text {
		if limit == 0 {
			return strings.TrimSpace(text[:i])
		}
		limit--
	}
	return text
}

// CleanTitle also applies the title limit after combining a prefix or suffix
// with an existing activity name.
func CleanTitle(s string) string {
	return limitTemplate(cleanTemplateLine(s), 255)
}

// RenderTemplate expands each token once so braces in activity data or
// fallbacks cannot introduce additional substitutions.
func RenderTemplate(tmpl string, ctx map[string]any, opts TemplateOptions) string {
	opts.Locale = templateLanguage(opts.Locale)
	rendered := templateToken.ReplaceAllStringFunc(tmpl, func(match string) string {
		key, fallback, _ := strings.Cut(match[1:len(match)-1], "|")
		value := renderTemplateValue(strings.TrimSpace(key), ctx, opts)
		if strings.TrimSpace(value) == "" {
			return fallback
		}
		return value
	})
	if !opts.Multiline {
		return CleanTitle(rendered)
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(rendered, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines {
		lines[i] = cleanTemplateLine(line)
	}
	return limitTemplate(strings.TrimSpace(strings.Join(lines, "\n")), 4000)
}

func renderTemplateValue(key string, ctx map[string]any, opts TemplateOptions) string {
	switch key {
	case "city":
		key = "start_city"
	case "country":
		key = "start_country"
	case "sport":
		key = "sport_type"
	case "sport_label":
		s, _ := ctx["sport_type"].(string)
		if def, ok := sport.GetSportDef(s); ok && def.Labels[opts.Locale] != "" {
			return def.Labels[opts.Locale]
		}
		return s
	case "weekday":
		started, _ := ctx["started_at"].(time.Time)
		if started.IsZero() {
			return ""
		}
		zone, _ := ctx["timezone"].(string)
		return templateWeekdays[opts.Locale][LocalActivityTime(started, &zone).Weekday()]
	case "weather_condition":
		condition, _ := ctx["weather_condition"].(string)
		return templateWeather[condition][templateLanguageIndex[opts.Locale]]
	case "distance", "distance_km":
		meters, ok := toFloatOK(ctx["distance_m"])
		if !ok {
			return ""
		}
		if key == "distance_km" {
			if meters > 0 && meters < 1000 {
				return templateDecimal(meters/1000, "en") + " km"
			}
			return fmt.Sprintf("%.0f km", math.Round(meters/1000))
		}
		if opts.Units == "imperial" {
			return templateDecimal(meters/1609.344, opts.Locale) + " mi"
		}
		return templateDecimal(meters/1000, opts.Locale) + " km"
	case "avg_temp":
		temp, ok := toFloatOK(ctx["weather_temp_c"])
		if !ok {
			temp, ok = toFloatOK(ctx["avg_temperature_c"])
		}
		if !ok {
			return ""
		}
		if opts.Units == "imperial" {
			return templateDecimal(temp*9/5+32, opts.Locale) + " °F"
		}
		return templateDecimal(temp, opts.Locale) + " °C"
	case "duration":
		if v, ok := toFloatOK(ctx["moving_time_s"]); ok {
			minutes := int(v) / 60
			if minutes >= 60 {
				return fmt.Sprintf("%dh%02dm", minutes/60, minutes%60)
			}
			return fmt.Sprintf("%dm", minutes)
		}
		return ""
	case "elevation_gain":
		if v, ok := toFloatOK(ctx["elevation_gain_m"]); ok {
			return fmt.Sprintf("%.0f", v)
		}
		return ""
	case "tss":
		if v, ok := toFloatOK(ctx["tss"]); ok {
			return fmt.Sprintf("%.0f", math.Round(v))
		}
		return ""
	}
	if _, ok := templateSourcesV2[key]; ok && isTemplateScalar(ctx[key]) {
		return fmt.Sprint(ctx[key])
	}
	return ""
}

func templateDecimal(value float64, locale string) string {
	rounded := math.Round(value*10) / 10
	// Normalize negative zero for very small subzero temperatures.
	n := strconv.FormatFloat(rounded+0, 'f', 1, 64)
	if locale != "en" {
		n = strings.Replace(n, ".", ",", 1)
	}
	return n
}
