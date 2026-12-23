package handler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	sporttax "github.com/skadia-app/skadia/services/api/internal/sport"
)

// pickRichestSource returns the activity with the most non-nil summary fields.
// This determines which source provides metadata (sport, times, etc.) for the merged activity.
func pickRichestSource(activities map[string]*model.Activity, sourceIDs []string) *model.Activity {
	var best *model.Activity
	bestScore := -1

	for _, id := range sourceIDs {
		act := activities[id]
		if act == nil {
			continue
		}
		score := activityFieldRichness(act)
		if score > bestScore {
			bestScore = score
			best = act
		}
	}
	return best
}

// A recorded zero is still a populated field. Equal scores leave the
// earlier recording in request order as the metadata source.
func activityFieldRichness(a *model.Activity) int {
	score := 0
	for _, present := range [...]bool{
		a.Title != nil, a.Description != nil, a.EndedAt != nil,
		a.ElapsedTimeS != nil, a.MovingTimeS != nil, a.DistanceM != nil,
		a.ElevationGainM != nil, a.ElevationLossM != nil,
		a.AvgSpeedMS != nil, a.MaxSpeedMS != nil,
		a.AvgHeartRate != nil, a.MaxHeartRate != nil,
		a.AvgPowerW != nil, a.MaxPowerW != nil, a.NormalizedPowerW != nil,
		a.AvgCadence != nil, a.AvgTemperatureC != nil,
		a.TSS != nil, a.GearID != nil, a.HasGPS,
	} {
		if present {
			score++
		}
	}
	return score
}

// createMergedActivity seeds the new row from the metadata source. Keep
// the explicit projection in sync with the INSERT. The stream merge fills
// the initially empty time range in the same transaction.
func createMergedActivity(ctx context.Context, q database.Querier, src *model.Activity) (*model.Activity, error) {
	newID := uuid.New().String()
	var createdAt, updatedAt time.Time
	err := q.QueryRow(ctx, `
		INSERT INTO activities (
			id, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			title, title_auto, title_is_manual, description,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m,
			max_elevation_m, min_elevation_m,
			avg_speed_ms, max_speed_ms, min_speed_ms,
			avg_heart_rate, max_heart_rate, min_heart_rate,
			avg_power_w, max_power_w, min_power_w, normalized_power_w,
			avg_cadence, max_cadence,
			avg_temperature_c, min_temperature_c, max_temperature_c,
			tss, trimp,
			is_indoor, has_gps,
			start_location, end_location,
			source, source_device,
			visibility, enrichment_status, has_edits,
			original_file_format, original_filename,
			tags,
			hide_map, data_visibility,
			start_city, end_city, start_state, start_country, start_country_code,
			end_country, end_country_code, location_country, location_country_code, visited_country_codes,
			is_round_trip, intensity, time_of_day,
			sport_type_is_manual,
			sunrise_at, sunset_at,
			total_calories,
				aerobic_training_effect, anaerobic_training_effect,
			training_load_peak,
			avg_spo2_pct, avg_respiration_rate, max_respiration_rate, min_respiration_rate,
			avg_stress_level,
			workout_rpe, workout_feel,
			session_rmssd_ms, sdrr_hrv_ms,
			avg_core_temperature_c, min_core_temperature_c, max_core_temperature_c,
			threshold_power_w,
			variability_index, efficiency_factor, aerobic_decoupling,
			lift_count, lift_distance_m, lift_ascent_m, lift_descent_m, lift_duration_s,
			net_distance_m, net_ascent_m, net_descent_m, exclude_lift_subtraction,
			location_lat, location_lng,
			weather_temp_min_c, weather_temp_max_c, weather_wind_speed_max_ms,
			garmin_activity_id, strava_activity_id, komoot_tour_id,
			is_commute,
			elevation_source, distance_source,
			is_electric,
			sport_conflict_pending,
			recording_device_id,
			total_cycles, total_work_j, total_fat_calories, metabolic_calories,
			total_moving_time_s,
			swim_stroke, pool_length_m, pool_length_unit,
			num_lengths, num_active_lengths,
			avg_stroke_count, avg_stroke_distance_m, stroke_count,
			zone_count,
			avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
			avg_vertical_oscillation_mm,
			avg_stance_time_ms, avg_stance_time_pct, avg_stance_time_balance_pct,
			avg_step_length_mm, avg_vertical_ratio_pct,
			avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct,
			max_pos_grade_pct, max_neg_grade_pct,
			avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
			max_pos_vertical_speed_ms, max_neg_vertical_speed_ms,
			avg_vam_ms, avg_altitude_m,
			total_fractional_ascent_m, total_fractional_descent_m,
			avg_left_torque_effectiveness_pct, avg_right_torque_effectiveness_pct,
			avg_left_pedal_smoothness_pct, avg_right_pedal_smoothness_pct,
			avg_combined_pedal_smoothness_pct,
			avg_left_pco_mm, avg_right_pco_mm,
			avg_left_power_phase_start_deg, avg_left_power_phase_end_deg,
			avg_left_power_phase_peak_start_deg, avg_left_power_phase_peak_end_deg,
			avg_right_power_phase_start_deg, avg_right_power_phase_end_deg,
			avg_right_power_phase_peak_start_deg, avg_right_power_phase_peak_end_deg,
			avg_power_position_w, max_power_position_w,
			avg_cadence_position, max_cadence_position,
			time_standing_s, stand_count,
			avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
			total_grit, total_flow, avg_grit, avg_flow,
			jump_count,
			max_ball_speed_ms, avg_ball_speed_ms,
			player_score, opponent_score, opponent_name,
			avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
			avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
			avg_depth_m, max_depth_m,
			surface_interval_s, dive_number,
			start_cns_pct, end_cns_pct, start_n2_pct, end_n2_pct, o2_toxicity_otu,
			avg_lap_time_s, best_lap_index, num_laps, first_lap_index,
			intensity_factor, left_right_balance,
			sport_profile_name, sport_index,
			nec_lat, nec_lng, swc_lat, swc_lng,
			workout_id,
			is_manual_entry, is_virtual,
			exclude_from_heatmap, exclude_from_stats,
			computed_tss, computed_np_w, computed_ngp_mps, tss_method, computed_if,
			timezone,
			num_sessions,
			vo2max_ml_kg_min, vo2max_calibrated, vo2max_hr_source, vo2max_speed_source,
			gps_accuracy_m
		)
		SELECT
			$2, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			title, title_auto, title_is_manual, description,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m,
			max_elevation_m, min_elevation_m,
			avg_speed_ms, max_speed_ms, min_speed_ms,
			avg_heart_rate, max_heart_rate, min_heart_rate,
			avg_power_w, max_power_w, min_power_w, normalized_power_w,
			avg_cadence, max_cadence,
			avg_temperature_c, min_temperature_c, max_temperature_c,
			tss, trimp,
			is_indoor, has_gps,
			start_location, end_location,
			source, source_device,
			visibility, 'pending', TRUE,
			original_file_format, original_filename,
			tags,
			hide_map, data_visibility,
			start_city, end_city, start_state, start_country, start_country_code,
			end_country, end_country_code, location_country, location_country_code, visited_country_codes,
			is_round_trip, intensity, time_of_day,
			sport_type_is_manual,
			sunrise_at, sunset_at,
			total_calories,
				aerobic_training_effect, anaerobic_training_effect,
			training_load_peak,
			avg_spo2_pct, avg_respiration_rate, max_respiration_rate, min_respiration_rate,
			avg_stress_level,
			workout_rpe, workout_feel,
			session_rmssd_ms, sdrr_hrv_ms,
			avg_core_temperature_c, min_core_temperature_c, max_core_temperature_c,
			threshold_power_w,
			variability_index, efficiency_factor, aerobic_decoupling,
			lift_count, lift_distance_m, lift_ascent_m, lift_descent_m, lift_duration_s,
			net_distance_m, net_ascent_m, net_descent_m, exclude_lift_subtraction,
			location_lat, location_lng,
			weather_temp_min_c, weather_temp_max_c, weather_wind_speed_max_ms,
			NULL::bigint, NULL::bigint, NULL::bigint,
			is_commute,
			elevation_source, distance_source,
			is_electric,
			sport_conflict_pending,
			recording_device_id,
			total_cycles, total_work_j, total_fat_calories, metabolic_calories,
			total_moving_time_s,
			swim_stroke, pool_length_m, pool_length_unit,
			num_lengths, num_active_lengths,
			avg_stroke_count, avg_stroke_distance_m, stroke_count,
			zone_count,
			avg_fractional_cadence, max_fractional_cadence, total_fractional_cycles,
			avg_vertical_oscillation_mm,
			avg_stance_time_ms, avg_stance_time_pct, avg_stance_time_balance_pct,
			avg_step_length_mm, avg_vertical_ratio_pct,
			avg_grade_pct, avg_pos_grade_pct, avg_neg_grade_pct,
			max_pos_grade_pct, max_neg_grade_pct,
			avg_pos_vertical_speed_ms, avg_neg_vertical_speed_ms,
			max_pos_vertical_speed_ms, max_neg_vertical_speed_ms,
			avg_vam_ms, avg_altitude_m,
			total_fractional_ascent_m, total_fractional_descent_m,
			avg_left_torque_effectiveness_pct, avg_right_torque_effectiveness_pct,
			avg_left_pedal_smoothness_pct, avg_right_pedal_smoothness_pct,
			avg_combined_pedal_smoothness_pct,
			avg_left_pco_mm, avg_right_pco_mm,
			avg_left_power_phase_start_deg, avg_left_power_phase_end_deg,
			avg_left_power_phase_peak_start_deg, avg_left_power_phase_peak_end_deg,
			avg_right_power_phase_start_deg, avg_right_power_phase_end_deg,
			avg_right_power_phase_peak_start_deg, avg_right_power_phase_peak_end_deg,
			avg_power_position_w, max_power_position_w,
			avg_cadence_position, max_cadence_position,
			time_standing_s, stand_count,
			avg_lev_motor_power_w, max_lev_motor_power_w, lev_battery_consumption_pct,
			total_grit, total_flow, avg_grit, avg_flow,
			jump_count,
			max_ball_speed_ms, avg_ball_speed_ms,
			player_score, opponent_score, opponent_name,
			avg_total_hemoglobin_conc, min_total_hemoglobin_conc, max_total_hemoglobin_conc,
			avg_saturated_hemoglobin_pct, min_saturated_hemoglobin_pct, max_saturated_hemoglobin_pct,
			avg_depth_m, max_depth_m,
			surface_interval_s, dive_number,
			start_cns_pct, end_cns_pct, start_n2_pct, end_n2_pct, o2_toxicity_otu,
			avg_lap_time_s, best_lap_index, num_laps, first_lap_index,
			intensity_factor, left_right_balance,
			sport_profile_name, sport_index,
			nec_lat, nec_lng, swc_lat, swc_lng,
			workout_id,
			is_manual_entry, is_virtual,
			exclude_from_heatmap, exclude_from_stats,
			computed_tss, computed_np_w, computed_ngp_mps, tss_method, computed_if,
			timezone,
			num_sessions,
			vo2max_ml_kg_min, vo2max_calibrated, vo2max_hr_source, vo2max_speed_source,
			gps_accuracy_m
		FROM activities WHERE id = $1
		RETURNING created_at, updated_at`,
		src.ID, newID,
	).Scan(&createdAt, &updatedAt)
	if err != nil {
		return nil, fmt.Errorf("create merged activity: %w", err)
	}
	// The merged activity is new in this transaction and stores no stream
	// rows yet: finalizeStreamsMerge widens a valid stream time range.
	if err := database.InitNewActivityStreamTimeRangeTx(ctx, q, newID); err != nil {
		return nil, fmt.Errorf("create merged activity: %w", err)
	}
	result := *src
	result.ID = newID
	result.CreatedAt = createdAt
	result.UpdatedAt = updatedAt
	return &result, nil
}

// fieldMapAggregates maps FieldMap keys to the correlated aggregate columns in the
// activities table. When the user chose a stream field from a non-richest source,
// the corresponding aggregates must be overwritten from that source. The
// governed totals of these fields (fieldMapTotals) are not listed: they reach
// the merged activity through the totals write path (readFusionTotalsColumns).
var fieldMapAggregates = map[string][]string{
	"hr":          {"avg_heart_rate", "max_heart_rate", "min_heart_rate"},
	"power":       {"avg_power_w", "max_power_w", "min_power_w", "normalized_power_w", "threshold_power_w"},
	"cadence":     {"avg_cadence", "max_cadence"},
	"speed":       {"min_speed_ms"},
	"altitude":    {"max_elevation_m", "min_elevation_m"},
	"temperature": {"avg_temperature_c", "min_temperature_c", "max_temperature_c"},
	"gps":         {"has_gps", "start_location", "end_location"},
}

// fieldMapTotals maps FieldMap keys to the governed totals that follow the
// chosen source, as fields of the merged activity's file totals.
var fieldMapTotals = map[string]func(ft *database.FileTotals) []**float64{
	"speed":    func(ft *database.FileTotals) []**float64 { return []**float64{&ft.AvgSpeedMS, &ft.MaxSpeedMS} },
	"altitude": func(ft *database.FileTotals) []**float64 { return []**float64{&ft.ElevationGainM, &ft.ElevationLossM} },
	"gps":      func(ft *database.FileTotals) []**float64 { return []**float64{&ft.DistanceM} },
}

// sessionOnlyCOALESCECols are nullable session-only columns that enrichment does NOT
// recompute. They are filled via COALESCE from other sources when the richest source
// has NULL. Excludes: enrichment-computed fields (time_of_day, timezone, sunrise_at,
// sunset_at, start_city, end_city, etc.), FieldMap-correlated fields (handled separately),
// external IDs (NULLed out explicitly) and aerobic_decoupling, where NULL says
// that the effort was not steady.
var sessionOnlyCOALESCECols = []string{
	// Training / health
	"training_load_peak", "aerobic_training_effect", "anaerobic_training_effect",
	"avg_spo2_pct", "avg_respiration_rate", "max_respiration_rate", "min_respiration_rate",
	"avg_stress_level", "workout_rpe", "workout_feel",
	"session_rmssd_ms", "sdrr_hrv_ms",
	"avg_core_temperature_c", "min_core_temperature_c", "max_core_temperature_c",
	"total_calories",
	// Computed metrics (from enrichment but session-sourced)
	"tss", "trimp",
	"variability_index", "efficiency_factor",
	"computed_tss", "computed_np_w", "computed_ngp_mps", "tss_method", "computed_if",
	"intensity_factor", "left_right_balance",
	// Movement / cycles
	"total_cycles", "total_work_j", "total_fat_calories", "metabolic_calories",
	"total_moving_time_s",
	// Swimming
	"swim_stroke", "pool_length_m", "pool_length_unit",
	"num_lengths", "num_active_lengths",
	"avg_stroke_count", "avg_stroke_distance_m", "stroke_count",
	"zone_count",
	// Cadence extended
	"avg_fractional_cadence", "max_fractional_cadence", "total_fractional_cycles",
	// Running dynamics
	"avg_vertical_oscillation_mm",
	"avg_stance_time_ms", "avg_stance_time_pct", "avg_stance_time_balance_pct",
	"avg_step_length_mm", "avg_vertical_ratio_pct",
	// Grade
	"avg_grade_pct", "avg_pos_grade_pct", "avg_neg_grade_pct",
	"max_pos_grade_pct", "max_neg_grade_pct",
	// Vertical speed
	"avg_pos_vertical_speed_ms", "avg_neg_vertical_speed_ms",
	"max_pos_vertical_speed_ms", "max_neg_vertical_speed_ms",
	"avg_vam_ms",
	// Altitude extended
	"avg_altitude_m", "total_fractional_ascent_m", "total_fractional_descent_m",
	// Pedal analytics
	"avg_left_torque_effectiveness_pct", "avg_right_torque_effectiveness_pct",
	"avg_left_pedal_smoothness_pct", "avg_right_pedal_smoothness_pct",
	"avg_combined_pedal_smoothness_pct",
	"avg_left_pco_mm", "avg_right_pco_mm",
	"avg_left_power_phase_start_deg", "avg_left_power_phase_end_deg",
	"avg_left_power_phase_peak_start_deg", "avg_left_power_phase_peak_end_deg",
	"avg_right_power_phase_start_deg", "avg_right_power_phase_end_deg",
	"avg_right_power_phase_peak_start_deg", "avg_right_power_phase_peak_end_deg",
	// Power/cadence by position
	"avg_power_position_w", "max_power_position_w",
	"avg_cadence_position", "max_cadence_position",
	// Standing/sitting
	"time_standing_s", "stand_count",
	// E-Bike
	"avg_lev_motor_power_w", "max_lev_motor_power_w", "lev_battery_consumption_pct",
	// MTB Grit/Flow
	"total_grit", "total_flow", "avg_grit", "avg_flow",
	// Jumps
	"jump_count",
	// Ball sports
	"max_ball_speed_ms", "avg_ball_speed_ms",
	"player_score", "opponent_score", "opponent_name",
	// Hemoglobin
	"avg_total_hemoglobin_conc", "min_total_hemoglobin_conc", "max_total_hemoglobin_conc",
	"avg_saturated_hemoglobin_pct", "min_saturated_hemoglobin_pct", "max_saturated_hemoglobin_pct",
	// Diving
	"avg_depth_m", "max_depth_m",
	"surface_interval_s", "dive_number",
	"start_cns_pct", "end_cns_pct", "start_n2_pct", "end_n2_pct", "o2_toxicity_otu",
	// Laps
	"avg_lap_time_s", "best_lap_index", "num_laps", "first_lap_index",
	// Misc session
	"sport_profile_name", "sport_index",
	"nec_lat", "nec_lng", "swc_lat", "swc_lng",
	// VO2max
	"vo2max_ml_kg_min", "vo2max_calibrated", "vo2max_hr_source", "vo2max_speed_source",
	// GPS metadata
	"gps_accuracy_m",
	// Lift stats
	"lift_count", "lift_distance_m", "lift_ascent_m", "lift_descent_m", "lift_duration_s",
	"net_distance_m", "net_ascent_m", "net_descent_m",
	// Weather
	"weather_temp_min_c", "weather_temp_max_c", "weather_wind_speed_max_ms",
	// Misc
	"num_sessions",
}

// applyFusionMetadataOverrides performs 3 post-INSERT steps on the merged activity:
//  1. NULL out external IDs and set source = 'fusion'
//  2. Override FieldMap-correlated aggregates from designated sources
//  3. COALESCE session-only fields from non-richest sources
//
// Steps 2 and 3 are optional: a failed override leaves the values of the
// metadata source and returns a warning. An error requires a rollback.
func applyFusionMetadataOverrides(
	ctx context.Context,
	tx pgx.Tx,
	mergedID string,
	richestSourceID string,
	fieldMap map[string]string,
	allActivities map[string]*model.Activity,
) ([]fusionWarning, error) {
	// recording_device_id and original_filename are also cleared: the merged
	// activity wasn't recorded by a single device, so frontends that derive a
	// device label from these fields would otherwise mis-label it as the
	// metadata source's device (e.g. "Garmin Instinct 2X") instead of "Fusion".
	if _, err := tx.Exec(ctx, `UPDATE activities SET
		garmin_activity_id = NULL,
		strava_activity_id = NULL,
		komoot_tour_id = NULL,
		source = 'fusion',
		source_device = NULL,
		recording_device_id = NULL,
		original_filename = NULL,
		original_file_format = NULL
	WHERE id = $1`, mergedID); err != nil {
		return nil, fmt.Errorf("null external IDs: %w", err)
	}

	var warnings []fusionWarning

	// Step 2: FieldMap-correlated aggregates.
	// For each FieldMap entry where the designated source differs from the richest
	// source (the one we INSERT-SELECT'd from), UPDATE the correlated aggregates.
	for field, sourceID := range fieldMap {
		if sourceID == richestSourceID || sourceID == "fuse" {
			continue // already correct from INSERT SELECT, or GPS fuse
		}
		cols := fieldMapAggregates[field]
		if len(cols) == 0 {
			continue
		}
		// Build SET clause: col1 = s.col1, col2 = s.col2, ...
		var setClauses []string
		for _, c := range cols {
			setClauses = append(setClauses, fmt.Sprintf("%s = s.%s", c, c))
		}
		query := fmt.Sprintf(
			`UPDATE activities t SET %s FROM activities s WHERE t.id = $1 AND s.id = $2`,
			strings.Join(setClauses, ", "),
		)
		ok, err := optionalFusionStep(ctx, tx, "fusion_merge_field_aggregates_nonfatal", func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, query, mergedID, sourceID)
			return err
		}, "field", field, "source", sourceID)
		if err != nil {
			return nil, fmt.Errorf("override aggregates of field %s: %w", field, err)
		}
		if !ok {
			warnings = append(warnings, fusionWarning{
				Code: "values_not_updated", Params: map[string]any{"field": field},
				Message: fmt.Sprintf("aggregate override for field %q failed — values may be from the metadata source", field),
			})
		}
	}

	// Step 3: COALESCE session-only fields from non-richest sources.
	// Build a list of other sources sorted by field-richness DESC (excluding richest).
	type scoredSource struct {
		id    string
		score int
	}
	var otherSources []scoredSource
	for id, act := range allActivities {
		if id != richestSourceID {
			otherSources = append(otherSources, scoredSource{id: id, score: activityFieldRichness(act)})
		}
	}
	slices.SortFunc(otherSources, func(a, b scoredSource) int {
		return b.score - a.score // DESC
	})

	if len(otherSources) > 0 && len(sessionOnlyCOALESCECols) > 0 {
		// Build SET clause: col = COALESCE(t.col, s.col) for each session-only column.
		var setClauses []string
		for _, c := range sessionOnlyCOALESCECols {
			setClauses = append(setClauses, fmt.Sprintf("%s = COALESCE(t.%s, s.%s)", c, c, c))
		}
		coalQuery := fmt.Sprintf(
			`UPDATE activities t SET %s FROM activities s WHERE t.id = $1 AND s.id = $2`,
			strings.Join(setClauses, ", "),
		)
		for _, src := range otherSources {
			ok, err := optionalFusionStep(ctx, tx, "fusion_merge_session_fields_nonfatal", func(sp pgx.Tx) error {
				_, err := sp.Exec(ctx, coalQuery, mergedID, src.id)
				return err
			}, "source", src.id)
			if err != nil {
				return nil, fmt.Errorf("fill session fields: %w", err)
			}
			if !ok {
				warnings = append(warnings, fusionWarning{
					Code: "details_incomplete", Params: map[string]any{"activity_id": src.id},
					Message: fmt.Sprintf("session fields COALESCE from source %s failed — some session data may be missing", src.id),
				})
			}
		}
	}

	return warnings, nil
}

// applyFusionSportSelection applies the sport the user chose for the result,
// also to the members of the group it is merged in. It returns those as they
// were before, to be reconciled after the commit.
func applyFusionSportSelection(ctx context.Context, q database.Querier, db *database.DB, mergedID string, selection *FusionSportSelection, groupID *string) (map[string]*model.Activity, error) {
	if selection == nil {
		return nil, nil
	}
	tuple, patch, err := sporttax.NormalizeSelectableSportTuple(selection.SportType, selection.SubType)
	if err != nil {
		return nil, err
	}
	if tuple.SportType == "multisport" {
		return nil, errors.New("choose a single sport for the merged recording")
	}
	isElectric := boolFromSelection(selection.IsElectric, patch.IsElectric, false)
	isIndoor := boolFromSelection(selection.IsIndoor, patch.IsIndoor, sporttax.IsIndoor(tuple.SportType, tuple.SubType))
	isVirtual := boolFromSelection(selection.IsVirtual, nil, false)
	var subType any
	if tuple.SubType != "" {
		subType = tuple.SubType
	}
	_, err = q.Exec(ctx, `
		UPDATE activities
		SET sport_type = $2,
		    sub_type = $3,
		    is_electric = $4,
		    is_indoor = $5,
		    is_virtual = $6,
		    exclude_from_heatmap = `+database.HeatmapExclusionSQL("", "$6::boolean")+`,
		    sport_type_is_manual = TRUE,
		    sport_conflict_pending = FALSE,
		    has_edits = TRUE
		WHERE id = $1`,
		mergedID, tuple.SportType, subType, isElectric, isIndoor, isVirtual,
	)
	if err != nil {
		return nil, err
	}
	if groupID != nil && *groupID != "" {
		tx, ok := q.(pgx.Tx)
		if !ok {
			return nil, fmt.Errorf("recording group sport sync requires transaction")
		}
		var subTypePtr *string
		if tuple.SubType != "" {
			subTypePtr = &tuple.SubType
		}
		return db.SetRecordingGroupSportTypeTx(ctx, tx, *groupID, database.RecordingGroupSportTuple{
			SportType:  tuple.SportType,
			SubType:    subTypePtr,
			IsElectric: new(isElectric),
			IsIndoor:   new(isIndoor),
			IsVirtual:  new(isVirtual),
		})
	}
	return nil, nil
}

// applyFusionDisplaySettings gives the merged activity the strictest settings
// of the recordings with the given ids (the sources and the legs of multisport
// sources): it contains data of all of them, so it must not show more than any
// single one. A virtual recording is excluded from the heatmap by its flag;
// with sportChosen the user has decided whether the result is virtual, and
// that exclusion no longer counts.
func applyFusionDisplaySettings(ctx context.Context, tx pgx.Tx, mergedID string, ids []string, sportChosen bool) error {
	rows, err := tx.Query(ctx, `
		SELECT COALESCE(visibility, ''), COALESCE(hide_map, false), data_visibility, exclude_from_stats, exclude_from_heatmap AND NOT ($2 AND is_virtual)
		FROM activities WHERE id = ANY($1::uuid[])`, ids, sportChosen)
	if err != nil {
		return fmt.Errorf("load display settings: %w", err)
	}
	narrowest := "public"
	var hideMap, excludeStats, excludeHeatmap bool
	dataVisibility := map[string]any{}
	var visibility string
	var hide, noStats, noHeatmap bool
	var data map[string]any
	if _, err := pgx.ForEachRow(rows, []any{&visibility, &hide, &data, &noStats, &noHeatmap}, func() error {
		narrowest = model.NarrowestVisibility(narrowest, visibility)
		hideMap = hideMap || hide
		excludeStats = excludeStats || noStats
		excludeHeatmap = excludeHeatmap || noHeatmap
		dataVisibility = model.CombineDataVisibility(dataVisibility, data)
		data = nil
		return nil
	}); err != nil {
		return fmt.Errorf("load display settings: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activities
		SET visibility = $2,
		    hide_map = $3,
		    data_visibility = $4,
		    exclude_from_stats = $5,
		    exclude_from_heatmap = exclude_from_heatmap OR $6
		WHERE id = $1`,
		mergedID, narrowest, hideMap, dataVisibility, excludeStats, excludeHeatmap,
	); err != nil {
		return fmt.Errorf("apply display settings: %w", err)
	}
	return nil
}

func boolFromSelection(preferred, fallback *bool, defaultValue bool) bool {
	if preferred != nil {
		return *preferred
	}
	if fallback != nil {
		return *fallback
	}
	return defaultValue
}
