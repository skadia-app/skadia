package database

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sixdouglas/suncalc"

	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// GetActivityAsMap returns an activity as a map for rule evaluation.
func (db *DB) GetActivityAsMap(ctx context.Context, activityID string) (map[string]any, error) {
	return getActivityAsMap(ctx, db.Pool, activityID, "")
}

// GetActivityAsMapTx returns an activity as a map inside an existing transaction
// (e.g. a readonly RLS-scoped transaction).
func (db *DB) GetActivityAsMapTx(ctx context.Context, tx pgx.Tx, activityID, userID string) (map[string]any, error) {
	if userID == "" {
		return nil, ErrNotFound
	}
	return getActivityAsMap(ctx, tx, activityID, userID)
}

func (db *DB) GetOwnedRuleInput(ctx context.Context, userID, activityID string) (map[string]any, error) {
	if userID == "" {
		return nil, ErrNotFound
	}
	return getActivityAsMap(ctx, db.Pool, activityID, userID)
}

func getActivityAsMap(ctx context.Context, q dbQueryer, activityID, userID string) (map[string]any, error) {
	m, err := scanActivityRuleMap(q.QueryRow(ctx, activityRuleMapSQL, activityID, userID))
	if err != nil || m == nil {
		return nil, err
	}
	if err := loadOptionalRuleInputs(ctx, q, activityID, m); err != nil {
		return nil, err
	}
	return m, nil
}

const activityRuleMapSQL = `
		SELECT
			a.sport_type, a.sub_type, a.source, a.intensity, a.title, a.description,
			COALESCE(a.is_indoor, false), a.is_electric, a.is_virtual, a.has_gps, a.visibility, COALESCE(a.hide_map, false), COALESCE(a.is_round_trip, false),
			a.elapsed_time_s, a.moving_time_s,
			EXTRACT(DOW FROM a.started_at AT TIME ZONE 'UTC')::int AS weekday,
			EXTRACT(MONTH FROM a.started_at AT TIME ZONE 'UTC')::int AS month,
			a.time_of_day,
			a.distance_m,
			a.avg_speed_ms, a.max_speed_ms, a.min_speed_ms,
			a.elevation_gain_m, a.elevation_loss_m, a.max_elevation_m, a.min_elevation_m,
			a.avg_heart_rate, a.max_heart_rate, a.min_heart_rate,
			a.avg_cadence, a.max_cadence,
			a.avg_power_w, a.max_power_w, a.min_power_w, a.normalized_power_w, a.tss, a.computed_tss, a.trimp, a.rule_unavailable_sources, a.import_pending_hash IS NOT NULL,
            COALESCE(a.exclude_from_heatmap,false), COALESCE(a.exclude_from_stats,false),
            COALESCE(ARRAY(SELECT t.name FROM tags t WHERE t.user_id=a.user_id AND t.is_system AND (t.category='weather' OR COALESCE(t.system_code, '') LIKE 'weather_%') ORDER BY 1), '{}'::text[]),
            COALESCE(ARRAY(SELECT lower(t.id::text) FROM tags t WHERE t.user_id=a.user_id AND t.is_system AND (t.category='weather' OR COALESCE(t.system_code, '') LIKE 'weather_%') ORDER BY 1), '{}'::text[]),
			a.avg_temperature_c, a.min_temperature_c, a.max_temperature_c,
			a.start_city, a.start_state, a.start_country, a.start_country_code, a.end_city,
			assigned.gear_id, assigned.gear_name,
			a.tags,
			COALESCE(ARRAY(
				SELECT DISTINCT lower(at.tag_id::text)
				FROM activity_tags at
				JOIN tags t ON t.id = at.tag_id AND t.user_id = a.user_id
				WHERE at.activity_id = a.id
				ORDER BY 1
			), '{}'::text[]) AS tag_ids,
			a.started_at,
			ST_Y(a.start_location::geometry) AS start_lat,
			ST_X(a.start_location::geometry) AS start_lon,
			ST_Y(a.end_location::geometry) AS end_lat,
			ST_X(a.end_location::geometry) AS end_lon,
			COALESCE(pc.cnt, 0) AS photo_count,
			COALESCE(lc.cnt, 0) AS detected_lap_count,
			a.lift_count, a.lift_ascent_m, a.lift_descent_m, a.lift_distance_m, a.lift_duration_s,
			a.net_ascent_m, a.net_descent_m, a.net_distance_m,
			COALESCE(cd.climb_count, 0) AS climb_count,
			cd.max_category AS climb_category_max,
			w.temp_c AS weather_temp_c,
			w.humidity AS weather_humidity,
			w.wind_speed_ms AS weather_wind_speed_ms,
			w.wind_gusts_ms AS weather_wind_gusts_ms,
			w.condition AS weather_condition,
			w.temp_min AS weather_temp_min_c,
			w.temp_max AS weather_temp_max_c,
			a.created_at AS activity_created_at,
			gt.summit_count, gt.highest_summit, gt.has_pass, gt.border_crossing_count,
			st.has_gastronomy_stop, st.stop_count,
			iv.has_structured_intervals, iv.interval_count,
			cd.has_hc_climb,
			sf.surface_row_count, sf.surface_paved_pct, sf.surface_gravel_pct, sf.surface_trail_pct, sf.surface_unknown_pct,
			a.is_commute,
			a.swim_stroke, a.pool_length_m, a.num_active_lengths,
			a.max_depth_m, a.avg_depth_m, a.end_cns_pct,
			a.jump_count, a.total_grit, a.avg_flow,
			a.avg_lev_motor_power_w, a.lev_battery_consumption_pct,
			a.parent_id, (COALESCE(a.num_sessions,0)>1 OR (a.sport_type='multisport' AND a.parent_id IS NULL AND EXISTS (SELECT FROM activities c WHERE c.parent_id=a.id AND c.user_id=a.user_id))),
			a.total_calories,
			a.aerobic_training_effect, a.anaerobic_training_effect,
			a.training_load_peak,
			a.avg_spo2_pct, a.avg_respiration_rate, a.avg_stress_level,
			a.session_rmssd_ms, a.avg_core_temperature_c, a.threshold_power_w,
			a.aerobic_decoupling, a.variability_index, a.efficiency_factor,
			a.intensity_factor, a.workout_rpe, a.workout_feel,
			a.updated_at, a.timezone, a.is_manual_entry, a.original_file_format,
			COALESCE(a.sport_type_is_manual, false), a.is_group_secondary,
			EXISTS (SELECT 1 FROM recording_group_members rgm WHERE rgm.activity_id = a.id)
				AND NOT a.is_group_secondary AS is_group_primary,
			EXISTS (SELECT 1 FROM activity_fusion_memberships afm
				WHERE afm.merged_id = a.id AND afm.user_id = a.user_id) AS is_fused,
			d.id::text, d.product_name, d.manufacturer
		FROM activities a
		LEFT JOIN devices d ON d.id = a.recording_device_id AND d.user_id = a.user_id
		LEFT JOIN LATERAL (
			SELECT g.id::text AS gear_id, g.name AS gear_name
			FROM activity_gear_assignments aga
			JOIN gear g ON g.id = aga.gear_id AND g.user_id = a.user_id
			WHERE aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary'
			LIMIT 1
		) assigned ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*)::int AS cnt FROM activity_photos WHERE activity_id = a.id
		) pc ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*)::int AS cnt FROM activity_detected_laps WHERE activity_id = a.id
		) lc ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*)::int AS climb_count,
			       MIN(CASE WHEN category ~ '^[0-9]+$' THEN category::int END) AS max_category,
			       COALESCE(BOOL_OR(category = 'HC'), false) AS has_hc_climb
			FROM activity_climbs WHERE activity_id = a.id
		) cd ON true
		LEFT JOIN LATERAL (
			SELECT temp_c, humidity, wind_speed_ms, wind_gusts_ms, condition,
			       MIN(temp_c) OVER () AS temp_min, MAX(temp_c) OVER () AS temp_max
			FROM activity_weather
			WHERE activity_id = a.id
			ORDER BY CASE reading_type WHEN 'single' THEN 0 WHEN 'start' THEN 1 ELSE 2 END
			LIMIT 1
		) w ON true
		LEFT JOIN LATERAL (
			SELECT
				COUNT(*) FILTER (WHERE category = 'summit')::int AS summit_count,
				(SELECT g.name FROM activity_geo_tags g
				 WHERE g.activity_id = a.id AND g.category = 'summit' AND g.name IS NOT NULL AND g.name <> ''
				 ORDER BY COALESCE(g.ele_m, g.ele) DESC NULLS LAST, g.name, g.id LIMIT 1) AS highest_summit,
				(COUNT(*) FILTER (WHERE category = 'pass') > 0) AS has_pass,
				COUNT(*) FILTER (WHERE category = 'border' AND admin_level = 2)::int AS border_crossing_count
			FROM activity_geo_tags WHERE activity_id = a.id
		) gt ON true
		LEFT JOIN LATERAL (
			SELECT
				(COUNT(*) FILTER (WHERE poi_category = 'gastronomy') > 0) AS has_gastronomy_stop,
				COUNT(*)::int AS stop_count
			FROM activity_stops WHERE activity_id = a.id
		) st ON true
		LEFT JOIN LATERAL (
			SELECT
				(COUNT(*) > 0) AS has_structured_intervals,
				COUNT(*)::int AS interval_count
			FROM activity_intervals WHERE activity_id = a.id
		) iv ON true
		LEFT JOIN LATERAL (
			SELECT
				COUNT(*)::int AS surface_row_count,
				COALESCE(SUM(percentage) FILTER (WHERE type IN ('asphalt','paved','concrete','concrete:plates','concrete:lanes','paving_stones','sett')), 0) AS surface_paved_pct,
				COALESCE(SUM(percentage) FILTER (WHERE type IN ('gravel','compacted','fine_gravel','pebblestone')), 0) AS surface_gravel_pct,
				COALESCE(SUM(percentage) FILTER (WHERE type IN ('ground','dirt','earth','grass','mud','sand','wood','woodchips','rock','stepping_stones')), 0) AS surface_trail_pct,
				COALESCE(SUM(percentage) FILTER (WHERE type NOT IN ('asphalt','paved','concrete','concrete:plates','concrete:lanes','paving_stones','sett','gravel','compacted','fine_gravel','pebblestone','ground','dirt','earth','grass','mud','sand','wood','woodchips','rock','stepping_stones') OR type IS NULL), 0) AS surface_unknown_pct
			FROM activity_enrichments WHERE activity_id = a.id AND category = 'surface'
		) sf ON true
		WHERE a.id = $1 AND ($2::text='' OR a.user_id=NULLIF($2,'')::uuid)`

func scanActivityRuleMap(row pgx.Row) (map[string]any, error) {
	var pendingImport, excludeHeatmap, excludeStats bool
	var (
		updatedAt                                                             pgtype.Timestamptz
		timezone, fileFormat, gearName, highestSummit                         *string
		deviceID, deviceName, manufacturer                                    *string
		isManualEntry, manualSport, secondary, primary, fused                 bool
		surfaceRowCount                                                       int
		unavailable, weatherTags, weatherTagIDs                               []string
		sportType, subType, source, intensity, title, description             *string
		isIndoor, isElectric, isVirtual, hasGPS, hideMap, isRoundTrip         bool
		visibility                                                            *string
		elapsedTimeS, movingTimeS                                             *int
		weekday, month                                                        *int
		timeOfDay                                                             []string
		distanceM, avgSpeedMS, maxSpeedMS, minSpeedMS                         *float64
		elevGainM, elevLossM, maxElevM, minElevM                              *float64
		avgHR, maxHR, minHR                                                   *float64
		avgCadence, maxCadence                                                *float64
		avgPowerW, maxPowerW, minPowerW, normPowerW, tss, computedTSS, trimp  *float64
		avgTempC, minTempC, maxTempC                                          *float64
		startCity, startState, startCountry, startCountryCode                 *string
		endCity                                                               *string
		gearID                                                                *string
		tags, tagIDs                                                          []string
		startedAt                                                             time.Time
		startLat, startLon                                                    *float64
		endLat, endLon                                                        *float64
		photoCount, detectedLapCount                                          int
		liftCount                                                             *int
		liftAscentM, liftDescentM, liftDistM                                  *float64
		liftDurationS                                                         *int
		netAscentM, netDescentM, netDistM                                     *float64
		climbCount                                                            int
		climbCategoryMax                                                      *int
		weatherTempC, weatherHumidity                                         *float64
		weatherWindSpeedMS, weatherWindGustsMS                                *float64
		weatherCondition                                                      *string
		weatherTempMinC, weatherTempMaxC                                      *float64
		activityCreatedAt                                                     time.Time
		summitCount, borderCrossingCount, stopCount, intervalCount            int
		hasPass, hasGastroStop, hasStructuredIntervals, hasHCClimb            bool
		surfacePavedPct, surfaceGravelPct, surfaceTrailPct, surfaceUnknownPct float64
		isCommute                                                             bool
		swimStroke                                                            *string
		poolLengthM                                                           *float64
		numActiveLengths                                                      *int
		maxDepthM, avgDepthM                                                  *float64
		endCnsPct                                                             *int16
		jumpCount                                                             *int
		totalGrit, avgFlow                                                    *float64
		avgLevMotorPowerW                                                     *int
		levBatteryPct                                                         *float64
		parentID                                                              *string
		isMultisportParent                                                    bool
		totalCalories                                                         *int
		aerobicTE, anaerobicTE                                                *float64
		trainingLoadPeak, avgRespirationRate, avgCoreTemperature              *float64
		avgSpo2Pct, avgStressLevel, sessionRmssdMs, thresholdPowerW           *int
		aerobicDecoupling, variabilityIndex                                   *float64
		efficiencyFactor, intensityFactor                                     *float64
		workoutRPE, workoutFeel                                               *int
	)

	err := row.Scan(
		&sportType, &subType, &source, &intensity, &title, &description,
		&isIndoor, &isElectric, &isVirtual, &hasGPS, &visibility, &hideMap, &isRoundTrip,
		&elapsedTimeS, &movingTimeS, &weekday, &month, &timeOfDay,
		&distanceM,
		&avgSpeedMS, &maxSpeedMS, &minSpeedMS,
		&elevGainM, &elevLossM, &maxElevM, &minElevM,
		&avgHR, &maxHR, &minHR,
		&avgCadence, &maxCadence,
		&avgPowerW, &maxPowerW, &minPowerW, &normPowerW, &tss, &computedTSS, &trimp, &unavailable, &pendingImport, &excludeHeatmap, &excludeStats, &weatherTags, &weatherTagIDs,
		&avgTempC, &minTempC, &maxTempC,
		&startCity, &startState, &startCountry, &startCountryCode, &endCity,
		&gearID, &gearName, &tags, &tagIDs,
		&startedAt,
		&startLat, &startLon,
		&endLat, &endLon,
		&photoCount, &detectedLapCount,
		&liftCount, &liftAscentM, &liftDescentM, &liftDistM, &liftDurationS,
		&netAscentM, &netDescentM, &netDistM,
		&climbCount, &climbCategoryMax,
		&weatherTempC, &weatherHumidity, &weatherWindSpeedMS, &weatherWindGustsMS,
		&weatherCondition, &weatherTempMinC, &weatherTempMaxC,
		&activityCreatedAt,
		&summitCount, &highestSummit, &hasPass, &borderCrossingCount,
		&hasGastroStop, &stopCount,
		&hasStructuredIntervals, &intervalCount,
		&hasHCClimb,
		&surfaceRowCount, &surfacePavedPct, &surfaceGravelPct, &surfaceTrailPct, &surfaceUnknownPct,
		&isCommute,
		&swimStroke, &poolLengthM, &numActiveLengths,
		&maxDepthM, &avgDepthM, &endCnsPct,
		&jumpCount, &totalGrit, &avgFlow,
		&avgLevMotorPowerW, &levBatteryPct,
		&parentID, &isMultisportParent,
		&totalCalories,
		&aerobicTE, &anaerobicTE,
		&trainingLoadPeak, &avgSpo2Pct, &avgRespirationRate, &avgStressLevel,
		&sessionRmssdMs, &avgCoreTemperature, &thresholdPowerW,
		&aerobicDecoupling, &variabilityIndex,
		&efficiencyFactor, &intensityFactor, &workoutRPE, &workoutFeel,
		&updatedAt, &timezone, &isManualEntry, &fileFormat, &manualSport, &secondary, &primary, &fused,
		&deviceID, &deviceName, &manufacturer,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get activity map: %w", err)
	}

	m := map[string]any{
		"is_indoor":          isIndoor,
		"is_electric":        isElectric,
		"is_virtual":         isVirtual,
		"is_commute":         isCommute,
		"has_gps":            hasGPS,
		"hide_map":           hideMap,
		"is_round_trip":      isRoundTrip,
		"photo_count":        photoCount,
		"detected_lap_count": detectedLapCount,
		"climb_count":        climbCount,
	}
	m["rule_unavailable_sources"] = unavailable
	m["rule_pending_import"] = pendingImport
	m["exclude_from_heatmap"] = excludeHeatmap
	m["exclude_from_stats"] = excludeStats
	m["rule_weather_tags"] = weatherTags
	if weatherTagIDs == nil {
		weatherTagIDs = []string{}
	}
	m["rule_weather_tag_ids"] = weatherTagIDs
	m["computed_tss"] = ruleValue(computedTSS)
	m["start_end_distance_m"] = nil
	m["sun_elevation"] = nil
	m["sport_type"] = ruleValue(sportType)
	m["sub_type"] = ruleValue(subType)
	m["source"] = ruleValue(source)
	m["intensity"] = ruleValue(intensity)
	m["title"] = ruleValue(title)
	m["description"] = ruleValue(description)
	m["visibility"] = ruleValue(visibility)
	m["elapsed_time_s"] = ruleValue(elapsedTimeS)
	m["moving_time_s"] = ruleValue(movingTimeS)
	m["weekday"] = ruleValue(weekday)
	m["month"] = ruleValue(month)
	m["distance_m"] = ruleValue(distanceM)
	m["avg_speed_ms"] = ruleValue(avgSpeedMS)
	m["max_speed_ms"] = ruleValue(maxSpeedMS)
	m["min_speed_ms"] = ruleValue(minSpeedMS)
	m["elevation_gain_m"] = ruleValue(elevGainM)
	m["elevation_loss_m"] = ruleValue(elevLossM)
	m["max_elevation_m"] = ruleValue(maxElevM)
	m["min_elevation_m"] = ruleValue(minElevM)
	m["avg_heart_rate"] = ruleValue(avgHR)
	m["max_heart_rate"] = ruleValue(maxHR)
	m["min_heart_rate"] = ruleValue(minHR)
	m["avg_cadence"] = ruleValue(avgCadence)
	m["max_cadence"] = ruleValue(maxCadence)
	m["avg_power_w"] = ruleValue(avgPowerW)
	m["max_power_w"] = ruleValue(maxPowerW)
	m["min_power_w"] = ruleValue(minPowerW)
	m["normalized_power_w"] = ruleValue(normPowerW)
	m["tss"] = ruleValue(tss)
	m["trimp"] = ruleValue(trimp)
	m["avg_temperature_c"] = ruleValue(avgTempC)
	m["min_temperature_c"] = ruleValue(minTempC)
	m["max_temperature_c"] = ruleValue(maxTempC)
	m["start_city"] = ruleValue(startCity)
	m["start_state"] = ruleValue(startState)
	m["start_country"] = ruleValue(startCountry)
	m["start_country_code"] = ruleValue(startCountryCode)
	m["end_city"] = ruleValue(endCity)
	m["gear_id"] = ruleValue(gearID)
	m["gear_name"] = ruleValue(gearName)
	m["highest_summit"] = ruleValue(highestSummit)
	m["recording_device_id"] = ruleValue(deviceID)
	m["recording_device_product_name"] = ruleValue(deviceName)
	m["recording_device_manufacturer"] = ruleValue(manufacturer)
	m["timezone"] = ruleValue(timezone)
	m["original_file_format"] = ruleValue(fileFormat)
	m["updated_at"] = updatedAt.Time
	m["is_manual_entry"] = isManualEntry
	m["sport_type_is_manual"] = manualSport
	m["is_group_secondary"] = secondary
	m["is_group_primary"] = primary
	m["is_fused"] = fused
	m["surface_row_count"] = surfaceRowCount
	m["start_lat"] = ruleValue(startLat)
	m["start_lon"] = ruleValue(startLon)
	m["end_lat"] = ruleValue(endLat)
	m["end_lon"] = ruleValue(endLon)
	m["lift_count"] = ruleValue(liftCount)
	m["lift_ascent_m"] = ruleValue(liftAscentM)
	m["lift_descent_m"] = ruleValue(liftDescentM)
	m["lift_distance_m"] = ruleValue(liftDistM)
	m["lift_duration_s"] = ruleValue(liftDurationS)
	m["net_ascent_m"] = ruleValue(netAscentM)
	m["net_descent_m"] = ruleValue(netDescentM)
	m["net_distance_m"] = ruleValue(netDistM)
	m["climb_category_max"] = ruleValue(climbCategoryMax)
	m["weather_temp_c"] = ruleValue(weatherTempC)
	m["weather_temp_min_c"] = ruleValue(weatherTempMinC)
	m["weather_temp_max_c"] = ruleValue(weatherTempMaxC)
	m["weather_humidity"] = ruleValue(weatherHumidity)
	m["weather_wind_speed_ms"] = ruleValue(weatherWindSpeedMS)
	m["weather_wind_gusts_ms"] = ruleValue(weatherWindGustsMS)
	m["weather_condition"] = ruleValue(weatherCondition)
	m["created_at"] = activityCreatedAt
	m["started_at"] = startedAt
	if timeOfDay != nil {
		m["time_of_day"] = timeOfDay
	}
	if tags == nil {
		tags = []string{}
	}
	m["tags"] = tags
	if tagIDs == nil {
		tagIDs = []string{}
	}
	m["tag_ids"] = tagIDs

	// Dynamic computed fields for rules engine
	if !isVirtual && startLat != nil && startLon != nil && !startedAt.IsZero() {
		pos := suncalc.GetPosition(startedAt, *startLat, *startLon)
		m["sun_elevation"] = pos.Altitude * 180 / math.Pi
	}
	if startLat != nil && startLon != nil && endLat != nil && endLon != nil {
		m["start_end_distance_m"] = rules.HaversineM(*startLat, *startLon, *endLat, *endLon)
	}

	// Enrichment-derived conditions
	m["has_summit"] = summitCount > 0
	m["summit_count"] = summitCount
	m["has_pass"] = hasPass
	m["border_crossing_count"] = borderCrossingCount
	m["has_gastronomy_stop"] = hasGastroStop
	m["stop_count"] = stopCount
	m["has_structured_intervals"] = hasStructuredIntervals
	m["interval_count"] = intervalCount
	m["has_hc_climb"] = hasHCClimb
	m["has_lift"] = liftCount != nil && *liftCount > 0
	m["surface_paved_pct"] = surfacePavedPct
	m["surface_gravel_pct"] = surfaceGravelPct
	m["surface_trail_pct"] = surfaceTrailPct
	m["surface_unknown_pct"] = surfaceUnknownPct
	m["commute_detected"] = isCommute

	// Sport-specific fields
	m["swim_stroke"] = ruleValue(swimStroke)
	m["pool_length_m"] = ruleValue(poolLengthM)
	m["num_active_lengths"] = ruleValue(numActiveLengths)
	m["max_depth_m"] = ruleValue(maxDepthM)
	m["avg_depth_m"] = ruleValue(avgDepthM)
	m["end_cns_pct"] = nil
	if endCnsPct != nil {
		m["end_cns_pct"] = int(*endCnsPct)
	}
	m["jump_count"] = ruleValue(jumpCount)
	m["total_grit"] = ruleValue(totalGrit)
	m["avg_flow"] = ruleValue(avgFlow)
	m["avg_lev_motor_power_w"] = ruleValue(avgLevMotorPowerW)
	m["lev_battery_consumption_pct"] = ruleValue(levBatteryPct)
	m["is_multisport_child"] = parentID != nil
	m["is_multisport_parent"] = isMultisportParent

	// Training metrics
	m["total_calories"] = ruleValue(totalCalories)
	m["aerobic_training_effect"] = ruleValue(aerobicTE)
	m["anaerobic_training_effect"] = ruleValue(anaerobicTE)
	m["training_load_peak"] = ruleValue(trainingLoadPeak)
	m["avg_spo2_pct"] = ruleValue(avgSpo2Pct)
	m["avg_respiration_rate"] = ruleValue(avgRespirationRate)
	m["avg_stress_level"] = ruleValue(avgStressLevel)
	m["session_rmssd_ms"] = ruleValue(sessionRmssdMs)
	m["avg_core_temperature_c"] = ruleValue(avgCoreTemperature)
	m["threshold_power_w"] = ruleValue(thresholdPowerW)
	m["aerobic_decoupling"] = ruleValue(aerobicDecoupling)
	m["variability_index"] = ruleValue(variabilityIndex)
	m["efficiency_factor"] = ruleValue(efficiencyFactor)
	m["intensity_factor"] = ruleValue(intensityFactor)
	m["workout_rpe"] = ruleValue(workoutRPE)
	m["workout_feel"] = ruleValue(workoutFeel)

	return m, nil
}

// An absent key means the source was unavailable. A loaded SQL NULL
// keeps its key and maps to nil, distinct from a measured zero.
func ruleValue[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

// Keep each lookup in its own savepoint. Only add keys for successful reads.
func loadOptionalRuleInputs(ctx context.Context, q dbQueryer, activityID string, m map[string]any) error {
	if err := withOptionalSavepoint(ctx, q, func(sq dbQueryer) error {
		efforts, err := getSegmentEffortsForActivityQ(ctx, sq, activityID)
		if err == nil {
			m["segment_efforts"] = efforts
		}
		return err
	}); err != nil {
		return err
	}
	if err := withOptionalSavepoint(ctx, q, func(sq dbQueryer) error {
		var types, ids []string
		if err := sq.QueryRow(ctx, `
            SELECT ARRAY(SELECT DISTINCT unnest(all_device_types) FROM activity_sensors WHERE activity_id=$1),
                   ARRAY(SELECT DISTINCT device_id::text FROM activity_sensors WHERE activity_id=$1 AND device_id IS NOT NULL)`, activityID).Scan(&types, &ids); err != nil {
			return err
		}
		m["has_sensor_type"] = types
		m["sensor_device_ids"] = ids
		return nil
	}); err != nil {
		return err
	}
	return nil
}

func getSegmentEffortsForActivityQ(ctx context.Context, q dbQueryer, activityID string) ([]map[string]any, error) {
	rows, err := q.Query(ctx, `
		SELECT
			se.segment_id::text,
			se.elapsed_time_s,
			(SELECT COUNT(*) + 1 FROM segment_efforts se2
			 WHERE se2.segment_id = se.segment_id AND se2.elapsed_time_s < se.elapsed_time_s
			 AND se2.user_id = se.user_id AND se2.superseded_at IS NULL)::int AS rank
		FROM segment_efforts se
		JOIN activities a ON a.id=se.activity_id AND a.user_id=se.user_id
 WHERE se.activity_id = $1 AND se.superseded_at IS NULL ORDER BY se.started_at,se.id`,
		activityID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := []map[string]any{}
	for rows.Next() {
		var segID string
		var elapsedS, rank int
		if err := rows.Scan(&segID, &elapsedS, &rank); err != nil {
			return nil, err
		}
		result = append(result, map[string]any{
			"segment_id":     segID,
			"elapsed_time_s": elapsedS,
			"rank":           rank,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
