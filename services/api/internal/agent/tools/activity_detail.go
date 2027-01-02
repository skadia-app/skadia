package tools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
	"golang.org/x/text/unicode/norm"
)

const recordingSchemaStart = `{"type":"object","required":["activity_id"],"properties":{"activity_id":{"type":"string","format":"uuid"},`
const recordingSchemaEnd = `},"additionalProperties":false}`

var detailSchema = json.RawMessage(recordingSchemaStart + `"section":{"type":"string","enum":["metrics","effort","recording","weather"]}` + recordingSchemaEnd)
var activityTagsSchema = json.RawMessage(recordingSchemaStart + `"offset":{"type":"integer","minimum":0,"maximum":2147483647}` + recordingSchemaEnd)

type recordingArgs struct {
	ActivityID string  `json:"activity_id"`
	Section    string  `json:"section"`
	Offset     float64 `json:"offset"`
	id         uuid.UUID
}

func recordingInput(name string, schema json.RawMessage, raw json.RawMessage) (recordingArgs, error) {
	var args recordingArgs
	if validateArgs(name, explained, schema, raw) != nil || json.Unmarshal(raw, &args) != nil {
		return args, agent.ToolInputError("invalid recording arguments")
	}
	id, canonical, ok := parseStrictUUID(args.ActivityID)
	if !ok {
		return args, agent.ToolInputError("activity_id must be a UUID")
	}
	args.id, args.ActivityID = id, canonical
	return args, nil
}

func executeGetActivityTags(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	args, err := recordingInput("get_activity_tags", activityTagsSchema, raw)
	if err != nil {
		return nil, err
	}
	// The schema checks the original number exactly. All permitted integers
	// fit in float64, including those written as 1.0 or 1e1 in JSON.
	offset := int64(args.Offset)
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	var tags []map[string]any
	var total int64
	err = withReadonlyPoolUserRepeatableReadTx(ctx, pool, userID, func(tx pgx.Tx) error {
		var err error
		tags, total, err = database.RecordingTagsTx(ctx, tx, userID, args.ActivityID, offset)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]any{"status": "not_found"}, nil
	}
	if err != nil {
		return nil, err
	}
	for _, tag := range tags {
		switch tag["assigned_by"] {
		case "manual", "agent_tool", "rule", "system", "enrichment", "auto", "migration", "merge", "trigger":
		default:
			tag["assigned_by"] = "unknown"
		}
	}
	result := map[string]any{"activity_id": args.ActivityID, "tags": tags, "total": total, "offset": offset, "count": len(tags)}
	if next := offset + int64(len(tags)); next < total {
		result["next_offset"] = next
	}
	return result, nil
}

// Importers can store arbitrary creator text. Report only a recognized
// activity source from the catalog, keeping a missing source distinct.
func recordingSource(value any) any {
	if value == nil {
		return nil
	}
	source := strings.ToLower(stringValue(value))
	for _, field := range rules.Fields {
		if field.Field == "source" && slices.Contains(field.Options, source) {
			return source
		}
	}
	return "unknown"
}

// A label is free text. Recognize explicit credential markers and token
// formats, but an unmarked password is indistinguishable from an ordinary name.
var deviceCredential = regexp.MustCompile(
	`(?i)(?:password|passwd|passwort|kennwort|pwd|mot de passe|contrasena|api[ _-]?(?:key|schlue?ssel)|(?:cle|clave|chiave)[ _-]?api)["']?(?:[:=]| )` +
		`|\bbearer +\S|://[^/\s@:]*:[^/\s@]+@` +
		`|(?:` + regexp.QuoteMeta(middleware.APITokenPrefix) + `|\bsk-)[a-z0-9_-]{20,}`)

func recordingDeviceLabel(value any) any {
	label := singleLineName(stringValue(value))
	// Match accented and decomposed markers alike without changing the displayed name.
	probe := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, norm.NFKD.String(label))
	if label == "" || deviceCredential.MatchString(probe) {
		// Withhold the entire label before projection, including multiword
		// values. Never expose a second device field in its place.
		return nil
	}
	return label
}

func cadenceUnit(s string) string {
	if s == "inline_skating" {
		return "spm"
	}
	switch sport.SegmentGroup(s) {
	case "foot", "ski":
		return "spm"
	case "swim", "paddle":
		return "/min"
	case "bike":
		return "U/min"
	default:
		return "rpm"
	}
}

// One object per section keeps unknown measurements and their units together
// even when the response has to be projected again for a smaller window.
func detailSectionSQL(section string) (string, string) {
	var fields string
	switch section {
	case "metrics":
		fields = `a.total_calories AS kcal, a.max_speed_ms, a.avg_cadence, a.max_cadence,
   a.min_elevation_m, a.max_elevation_m, ` + activityDescent
	case "effort":
		fields = `CASE WHEN load.computed IS NOT NULL THEN load.computed ELSE a.tss END AS training_load,
   CASE WHEN load.computed IS NOT NULL THEN 'computed_tss' WHEN a.tss IS NOT NULL THEN 'tss' END AS source,
   CASE WHEN load.computed IS NOT NULL THEN a.tss_method END AS method,
   ` + database.TrainingLoadPendingSQL + ` OR ` + database.TrainingLoadQueuedSQL + ` AS calculation_pending, a.workout_rpe, a.workout_feel, a.intensity
   FROM (SELECT CASE WHEN NOT ` + database.TrainingLoadPendingSQL + ` THEN a.computed_tss END AS computed) load`
	case "recording":
		fields = `a.is_round_trip, a.time_of_day, a.source,
   COALESCE(NULLIF((SELECT ` + database.RecordingDeviceNameSQL + ` FROM devices rd
         WHERE rd.id=a.recording_device_id AND rd.user_id=a.user_id),''),a.source_device) AS device,
   a.lift_count, a.lift_distance_m, a.lift_ascent_m, a.lift_descent_m, a.lift_duration_s`
	case "weather":
		fields = `CASE WHEN w.reading_type IN ('single','start','summit','midpoint') THEN w.reading_type ELSE 'unknown' END AS reading_type,
   w.temp_c, w.condition,
   w.wind_speed_ms, w.precipitation_mm`
	default:
		return "", ""
	}
	return "to_jsonb(extra) AS section_values, ", " CROSS JOIN LATERAL (SELECT " + fields + ") extra "
}

func executeGetActivityDetail(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	args, err := recordingInput("get_activity_detail", detailSchema, raw)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	err = withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		sql, params := buildActivityDetailSQL(userID, args, cal)
		var err error
		rows, err = statisticsRows(ctx, tx, sql, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return map[string]any{"status": "not_found"}, nil
	}
	activity := rows[0]
	formatLiftValues(activity, activity, "distance_km", "distance_m", func(m float64) float64 { return math.Round((m/1000)*100) / 100 })
	delete(activity, "distance_m_with_lifts")
	delete(activity, "distance_m")
	// Moving time and the device timer are unknown for some recordings. The timer
	// has no text, which would show a short running one as zero.
	for _, field := range []struct{ column, name string }{{"elapsed_time_s", "duration"}, {"moving_time_s", "moving_time"}} {
		seconds := activity[field.column]
		delete(activity, field.column)
		addDuration(activity, field.name, seconds)
	}
	if timer := activity["timer_time_s"]; timer != nil {
		activity["device_timer_s"] = timer
	}
	delete(activity, "timer_time_s")
	activity["is_secondary"] = boolValue(activity["is_group_secondary"]) || boolValue(activity["parent_secondary"])
	delete(activity, "parent_secondary")
	for _, key := range []string{"parent_id", "recording_group_id"} {
		if activity[key] == nil {
			delete(activity, key)
		}
	}
	dropMissingProposal(activity)
	result := map[string]any{"activity": activity}
	if args.Section != "" {
		result["section"] = args.Section
		values := activity["section_values"].(map[string]any)
		delete(activity, "section_values")
		if args.Section == "recording" {
			values["source"] = recordingSource(values["source"])
			values["device"] = recordingDeviceLabel(values["device"])
		}
		if args.Section == "metrics" {
			values["cadence_unit"] = cadenceUnit(stringValue(activity["sport_type"]))
			if values["elevation_loss_m_with_lifts"] == nil {
				delete(values, "elevation_loss_m_with_lifts")
			}
		}
		activity[args.Section] = values
	}
	return result, nil
}

func buildActivityDetailSQL(userID string, args recordingArgs, cal database.OutingCalendar) (string, []any) {
	params := []any{userID, args.id, enrichment.WeatherConditionLabels()}
	sectionColumn, sectionJoin := detailSectionSQL(args.Section)
	sql := "SELECT " + activityRowColumns("", "") + ", a.sport_type, a.sub_type, a.is_electric, a.is_indoor, a.is_virtual, " + commuteColumn(nil) + ", a.started_at, a.elapsed_time_s, a.moving_time_s, a.timer_time_s, " +
		activityMeasures + ", " + excludedFromStatsSQL + `,
		to_char(local_day, 'YYYY-MM-DD') AS local_date, a.visibility, whole.id::text AS parent_id,
		a.is_group_secondary, whole.is_group_secondary AS parent_secondary,
		(SELECT grp.id::text FROM recording_group_members m JOIN recording_groups grp ON grp.id=m.group_id
		    WHERE m.activity_id=a.id) AS recording_group_id,
		EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE m.source_id=a.id AND m.user_id=a.user_id) AS is_fusion_source,
		` + sectionColumn +
		"a.avg_heart_rate, a.max_heart_rate, a.avg_speed_ms, a.avg_power_w, " +
		"a.start_state, a.start_country, a.start_country_code, a.end_country, a.end_country_code, a.visited_country_codes, " +
		"a.tss, a.description, w.temp_c AS weather_temp_c, " +
		"w.condition AS weather_condition, " +
		"g.name AS gear_name, " + workshop.ProposalStatusSQL("g") + " AS gear_review_status, " +
		"(SELECT COUNT(*) FROM activity_photos ap WHERE ap.activity_id = a.id AND ap.user_id = a.user_id) AS photo_count, " +
		"(SELECT COUNT(*) FROM activity_geo_tags gt WHERE gt.activity_id = a.id) AS geo_tag_count " +
		"FROM activities a " + activityNetJoin + cal.RecordingDayJoinSQL(&params) +
		"LEFT JOIN activity_gear_assignments aga ON aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary' " +
		"LEFT JOIN gear g ON g.id = aga.gear_id AND g.user_id = a.user_id " +
		"LEFT JOIN LATERAL (SELECT aw.temp_c, CASE WHEN aw.condition = ANY($3::text[]) THEN aw.condition END AS condition, aw.reading_type, aw.wind_speed_ms, aw.precipitation_mm FROM activity_weather aw WHERE aw.activity_id = a.id " +
		"ORDER BY CASE aw.reading_type WHEN 'single' THEN 0 WHEN 'start' THEN 1 ELSE 2 END, aw.created_at, aw.id LIMIT 1) w ON true " + sectionJoin +
		"WHERE a.user_id = $1 AND a.id = $2"
	return sql, params
}
