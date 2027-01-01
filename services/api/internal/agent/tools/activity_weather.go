package tools

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	liveWeatherPurpose  = "live_weather"
	liveWeatherProvider = "Open-Meteo"
	// weatherSourceExternal marks a value of a weather model. It was not
	// measured at the place.
	weatherSourceExternal = "external_estimate"
)

// Replaced in tests.
var (
	weatherNow         = time.Now
	fetchWeatherHourFn = enrichment.FetchWeatherHour
)

func QueryWeatherAtPointTimeTool() *Tool {
	return &Tool{
		Name:  weatherToolName,
		Group: GroupRouting,
		// Also accepts plain coordinates, but has no argument that tells both apart.
		Rights: rightsIn(agent.ScopeActivities),
		// Can call an external service on demand.
		ForeignText: ForeignTextExternal,
		Requires:    []string{"get_agent_service_status"},
		Input:       weatherInput,
		StrictArgs:  true,
		Description: "Stored weather of an activity, or an external estimate for a track point or a place. " +
			"activity_id alone lists the stored values; add at_time or offset_s for one moment. " +
			"stored_then_fetch asks the external service only if the activity has no stored weather. " +
			"A place needs lat, lng, mode fetch_only and at_time, or query_kind current_place for now. No forecasts.",
		InputSchema:      weatherSchema,
		Permission:       PermissionRead,
		RateLimitPerHour: 120,
		Timeout:          15 * time.Second,
		IsUserOwned:      true,
		ExecuteRead:      executeQueryWeatherAtPointTime,
	}
}

var weatherInput = explainedWith(parseWeatherRequest)

func executeQueryWeatherAtPointTime(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	if err := validateArgs(weatherToolName, weatherInput, weatherSchema, raw); err != nil {
		return nil, err
	}
	req, err := parseWeatherRequest(raw)
	if err != nil {
		return nil, err
	}
	call := weatherCall{deps: deps, userID: userID, req: req, now: weatherNow().UTC(), quota: liveWeatherQuotaNotConsumed()}
	if released, ok := approvedExternalRead(ctx, weatherToolName, liveWeatherPurpose); ok {
		if plan, ok := released.(weatherPlan); ok {
			call.now = plan.Now
		}
	}
	if req.At.After(call.now) {
		return nil, agent.ToolInputError("the requested time must not be in the future")
	}
	return call.run(ctx)
}

// weatherCall is one run of the tool.
type weatherCall struct {
	deps   *Deps
	userID string
	req    weatherRequest
	// now is taken once per call. A place asked about now keeps this time.
	now   time.Time
	match activityWeather
	quota map[string]any
}

// run answers from the stored weather first and looks outside only when the
// form and the mode of the call ask for it.
func (c *weatherCall) run(ctx context.Context) (any, error) {
	if c.req.ActivityID == "" {
		return c.lookUp(ctx, c.placeTarget())
	}
	var err error
	if c.match, err = matchActivityWeather(ctx, c.deps, c.userID, c.req); err != nil {
		return nil, err
	}
	match := c.match
	switch {
	case !match.Found:
		return c.answer("not_found", "activity_not_found", nil), nil
	case match.Target.After(c.now):
		return nil, agent.ToolInputError("the requested time must not be in the future")
	case c.req.targeted() && !match.EndKnown:
		return c.answer("not_found", "activity_end_unknown", nil), nil
	case len(match.Rows) > 0:
		return c.answer("ok", "ok", map[string]any{
			"source": weatherKindStored, "weather": match.Rows, "count": len(match.Rows), "total": match.Total,
		}), nil
	case match.Stored > 0 && !c.req.targeted():
		return c.answer("not_found", "no_usable_stored_weather", nil), nil
	case match.Stored > 0:
		return c.answer("not_found", "no_weather_for_time", nil), nil
	case c.req.Mode == weatherModeStored:
		return c.answer("not_found", "no_stored_weather", nil), nil
	case match.Point.Status == weatherPointAmbiguous:
		return c.answer("not_found", "ambiguous_point", nil), nil
	case match.Point.Status != weatherPointMatched:
		return c.answer("not_found", "no_point_for_time", nil), nil
	}
	target := enrichment.WeatherRequest{Lat: match.Point.Lat, Lng: match.Point.Lng, At: match.Target}
	if match.Point.ElevationM != nil {
		// Whole meters are sent, so a point just above the sea has none.
		target.ElevationM = max(0, math.Round(*match.Point.ElevationM))
	}
	return c.lookUp(ctx, target)
}

func (c *weatherCall) placeTarget() enrichment.WeatherRequest {
	at := c.req.At
	if c.req.Kind == weatherKindCurrent {
		at = c.now
	}
	return enrichment.WeatherRequest{Lat: c.req.Lat, Lng: c.req.Lng, At: at}
}

// weatherPlan is one lookup as the user releases it. Now is the time of the
// call, so a place asked about now keeps it while the question is open.
type weatherPlan struct {
	UserID, ActivityID string
	Kind, Mode         string
	Now                time.Time
	TargetMicros       int64
	Lookup             enrichment.WeatherLookup
}

func (c *weatherCall) lookUp(ctx context.Context, target enrichment.WeatherRequest) (any, error) {
	cfg := liveWeatherConfigFromEnv()
	if reason := liveWeatherBlocked(cfg); reason != "" {
		return c.answer("unavailable", reason, nil), nil
	}
	// The service that has the data depends on the age of the target, so the
	// current clock counts here. What is resolved now is what is sent.
	lookup := enrichment.ResolveWeatherLookup(target, weatherNow())
	released, asked := approvedExternalRead(ctx, weatherToolName, liveWeatherPurpose)
	if asked || cfg.Policy == "manual_confirm" {
		plan := weatherPlan{
			UserID: c.userID, ActivityID: c.req.ActivityID, Kind: c.req.Kind, Mode: c.req.Mode,
			Now: c.now, TargetMicros: target.At.UnixMicro(), Lookup: lookup,
		}
		c.quota = peekLiveWeatherQuota(ctx, c.deps, c.userID, cfg, time.Now().UTC())
		switch {
		case c.quota["status"] == "rate_limited":
			return c.answer("rate_limited", "rate_limited", nil), nil
		case asked && released != any(plan):
			return c.answer("unavailable", "confirmation_outdated", nil), nil
		case asked:
		case hasInteractiveExternalConfirm(ctx):
			return nil, weatherQuestion(plan, target.At)
		default:
			var extra map[string]any
			if calledFromOutside(ctx) {
				extra = map[string]any{"next_action": consentNotPossibleNext, "user_message": consentNotPossibleText}
			}
			return c.answer("unavailable", "requires_user_confirmation", extra), nil
		}
	}
	c.quota = consumeLiveWeatherQuota(ctx, c.deps, c.userID, cfg, time.Now().UTC())
	if c.quota["status"] == "rate_limited" {
		return c.answer("rate_limited", "rate_limited", nil), nil
	}
	reading, hour, err := fetchWeatherHourFn(ctx, lookup, target.At, c.now)
	if err != nil || reading == nil {
		return c.answer("unavailable", "live_weather_unreachable", nil), nil
	}
	return c.answer("ok", "ok", map[string]any{
		"source": weatherSourceExternal, "weather": []map[string]any{externalWeatherRow(reading, lookup, hour, target.At)}, "count": 1, "total": 1,
	}), nil
}

// weatherQuestion shows exactly what would be sent.
func weatherQuestion(plan weatherPlan, at time.Time) error {
	summary := "Look up past weather with an external service?"
	if plan.Kind == weatherKindCurrent {
		summary = "Look up the current weather with an external service?"
	}
	preview := sentPlace(plan.Lookup)
	maps.Copy(preview, map[string]any{
		"kind":       "external_read",
		"purpose":    liveWeatherPurpose,
		"provider":   liveWeatherProvider,
		"model":      plan.Lookup.Model,
		"time":       at.UTC().Format(time.RFC3339),
		"query_kind": plan.Kind,
	})
	return &errExternalReadConfirmNeeded{
		ToolName: weatherToolName, Purpose: liveWeatherPurpose, Summary: summary, Preview: preview, Plan: plan,
	}
}

// sentPlace returns the place of a lookup as rounded for the service. The
// altitude is part of it only when it is sent.
func sentPlace(lookup enrichment.WeatherLookup) map[string]any {
	out := map[string]any{}
	for key, sent := range map[string]string{"lat": lookup.Lat, "lng": lookup.Lng, "elevation_m": lookup.Elevation} {
		if value, err := strconv.ParseFloat(sent, 64); err == nil {
			out[key] = value
		}
	}
	return out
}

// externalWeatherRow names the full hour the model value is for. It is no
// measurement, so it has no record_time.
func externalWeatherRow(r *model.WeatherReading, lookup enrichment.WeatherLookup, hour, target time.Time) map[string]any {
	row := sentPlace(lookup)
	maps.Copy(row, map[string]any{
		"source":              weatherSourceExternal,
		"provider":            liveWeatherProvider,
		"model":               lookup.Model,
		"model_hour":          hour.UTC(),
		"seconds_from_target": hour.Sub(target).Abs().Seconds(),
		"temp_c":              r.TempC,
		"apparent_temp_c":     r.ApparentTempC,
		"precipitation_mm":    r.PrecipitationMM,
		"wind_speed_ms":       r.WindSpeedMS,
		"wind_gusts_ms":       r.WindGustsMS,
		"humidity":            r.Humidity,
		"uv_index":            r.UVIndex,
		"freezing_level_m":    r.FreezingLevelM,
		"condition":           r.Condition,
		"tags":                r.Tags,
	})
	return row
}

// answer builds the result. It names the times the values belong to: the
// requested one, the one of the track point and, in each row, its own.
func (c *weatherCall) answer(status, detail string, extra map[string]any) map[string]any {
	hint := weatherHints[detail]
	out := map[string]any{
		"status":        status,
		"detail_status": detail,
		"query_kind":    c.req.Kind,
		"mode":          c.req.Mode,
		"rate_limit":    c.quota,
		"missing":       hint.missing,
		"needs":         hint.needs,
		"next_action":   hint.next,
		"user_message":  hint.message,
		"weather":       []map[string]any{},
		"count":         0,
	}
	switch status {
	case "rate_limited":
		out["blocking_reason"] = "rate_limited"
	case "unavailable":
		if detail == "requires_user_confirmation" || detail == "confirmation_outdated" {
			out["blocking_reason"] = detail
		}
	}
	target := c.match.Target
	if c.req.ActivityID == "" {
		target = c.placeTarget().At
	}
	if !target.IsZero() {
		out["target_time"] = target.UTC()
	}
	if point := c.match.Point; point.Status != "" {
		out["track_point"] = point.result(target)
	}
	if c.match.Found && !c.match.EndKnown {
		out["activity_end"] = "unknown"
	}
	if c.match.Undated > 0 {
		out["undated_count"] = c.match.Undated
	}
	maps.Copy(out, extra)
	return out
}

func (p weatherPoint) result(target time.Time) map[string]any {
	out := map[string]any{"status": p.Status}
	if p.Status == weatherPointMissing {
		return out
	}
	out["time"] = p.Time
	out["seconds_from_target"] = p.Time.Sub(target).Abs().Seconds()
	if p.Status == weatherPointMatched {
		out["lat"], out["lng"], out["elevation_m"] = p.Lat, p.Lng, p.ElevationM
	}
	return out
}

type weatherHint struct {
	missing, needs []string
	next, message  string
}

// weatherHints explains each detail_status. The next step differs between
// data that does not exist, a call to correct and a lookup that is not open.
var weatherHints = map[string]weatherHint{
	"ok": {[]string{}, []string{}, "answer_with_weather_result", "Weather data was found."},
	"activity_not_found": {
		[]string{"activity"}, []string{"activity_id"}, "look_up_the_activity",
		"No activity with this ID was found.",
	},
	"activity_end_unknown": {
		[]string{"activity_end"}, []string{"list_of_stored_weather"}, "list_stored_weather_without_a_time",
		"The end of the activity is unknown, so no single moment of it can be checked.",
	},
	"no_stored_weather": {
		[]string{"stored_activity_weather"}, []string{"stored_weather_or_live_weather"}, "report_no_stored_weather_or_try_live_if_allowed",
		"No stored weather data exists for this activity.",
	},
	"no_usable_stored_weather": {
		[]string{"usable_stored_weather"}, []string{}, "report_no_usable_stored_weather",
		"The activity has stored weather, but no usable observation within the activity's time range.",
	},
	"no_weather_for_time": {
		[]string{"stored_weather_with_a_matching_time"}, []string{"another_time_of_the_activity"}, "report_no_stored_weather_for_this_time",
		"The activity has stored weather, but none that can be assigned to this time.",
	},
	"no_point_for_time": {
		[]string{"weather_point_time"}, []string{"activity_with_track_positions"}, "report_missing_track_position",
		"The activity has no stored position to look up weather for.",
	},
	"ambiguous_point": {
		[]string{"weather_point_time"}, []string{"another_time_of_the_activity"}, "report_ambiguous_track_position",
		"The track has several positions or altitudes at this time, so the place is not clear.",
	},
	"live_weather_disabled": {
		[]string{"live_weather_policy"}, []string{"weather_configuration"}, "report_weather_capability_limit",
		"Live weather lookups are disabled.",
	},
	"skipped_by_privacy_policy": {
		[]string{"external_weather_policy"}, []string{"weather_configuration"}, "report_weather_capability_limit",
		"External weather lookups are blocked by the privacy policy.",
	},
	"live_weather_unconfigured": {
		[]string{"weather_provider_config"}, []string{"weather_configuration"}, "report_weather_capability_limit",
		"Live weather lookups are not configured.",
	},
	"requires_user_confirmation": {
		[]string{"user_confirmation"}, []string{"user_confirmation"}, "request_user_confirmation_for_live_weather",
		"The live weather lookup needs a manual confirmation.",
	},
	"confirmation_outdated": {
		[]string{"user_confirmation"}, []string{"user_confirmation"}, "repeat_the_call_for_a_new_confirmation",
		"The lookup changed while the confirmation was open, so nothing was sent. It needs a new confirmation.",
	},
	"rate_limited": {
		[]string{}, []string{"wait_for_weather_rate_limit"}, "report_weather_rate_limit",
		"The weather lookup limit has been reached.",
	},
	"live_weather_unreachable": {
		[]string{"weather_provider_reachable"}, []string{"weather_service"}, "report_weather_provider_unreachable",
		"The weather service is unreachable or has no data for this time.",
	},
}

// liveWeatherBlocked returns why the installation does not look up weather.
func liveWeatherBlocked(cfg liveWeatherConfig) string {
	switch cfg.Policy {
	case "disabled":
		return "live_weather_disabled"
	case "blocked":
		return "skipped_by_privacy_policy"
	}
	if !cfg.ProviderEnabled {
		return "live_weather_unconfigured"
	}
	return ""
}
