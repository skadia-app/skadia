package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetEnrichmentSettings returns enrichment settings for a user, creating defaults if missing.
func (db *DB) GetEnrichmentSettings(ctx context.Context, userID string) (*model.EnrichmentSettings, error) {
	var s model.EnrichmentSettings
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO user_enrichment_settings (user_id)
		VALUES ($1)
		ON CONFLICT (user_id) DO UPDATE SET user_id = $1
		RETURNING user_id, enable_summit_detection, enable_weather_enrichment,
			enable_stop_detection, enable_ascent_detection,
			enable_auto_naming, auto_title_display_policy, enable_lap_detection,
			climb_min_gradient_pct, climb_min_elevation_m,
			round_trip_threshold_m, ocr_invoice_prompt, ocr_gear_prompt,
			enable_lift_detection, enable_settlement_detection, enable_border_detection,
			enable_water_detection, enable_forest_detection, enable_surface_detection,
			enable_interval_detection, enable_embeddings,
			photo_preview_size, terra_incognita_radius_m,
			route_duplicate_hausdorff_m, route_duplicate_length_diff_km,
			video_clip_frames, phash_threshold_bits,
			geocode_fallback_provider, geocode_fallback_url, geocode_fallback_timeout_s,
			summit_detection_radius_m, enable_difficulty_scales,
			enable_lift_detection_osm, enable_lift_detection_heuristic,
			enable_value_auto_correction, geosearch_online_enabled`,
		userID,
	).Scan(
		&s.UserID, &s.EnableSummitDetection, &s.EnableWeatherEnrichment,
		&s.EnableStopDetection, &s.EnableAscentDetection,
		&s.EnableAutoNaming, &s.AutoTitleDisplayPolicy, &s.EnableLapDetection, &s.ClimbMinGradientPct, &s.ClimbMinElevationM,
		&s.RoundTripThresholdM, &s.OCRInvoicePrompt, &s.OCRGearPrompt,
		&s.EnableLiftDetection, &s.EnableSettlementDetection, &s.EnableBorderDetection,
		&s.EnableWaterDetection, &s.EnableForestDetection, &s.EnableSurfaceDetection,
		&s.EnableIntervalDetection, &s.EnableEmbeddings,
		&s.PhotoPreviewSize, &s.TerraIncognitaRadiusM,
		&s.RouteDuplicateHausdorffM, &s.RouteDuplicateLengthDiffKm,
		&s.VideoClipFrames, &s.PhashThresholdBits,
		&s.GeocodeFallbackProvider, &s.GeocodeFallbackURL, &s.GeocodeFallbackTimeoutS,
		&s.SummitDetectionRadiusM, &s.EnableDifficultyScales,
		&s.EnableLiftDetectionOSM, &s.EnableLiftDetectionHeuristic,
		&s.EnableValueAutoCorrection, &s.GeosearchOnlineEnabled,
	)
	if err != nil {
		return nil, fmt.Errorf("get enrichment settings: %w", err)
	}
	return &s, nil
}

// UpdateEnrichmentSettings updates enrichment settings for a user.
func (db *DB) UpdateEnrichmentSettings(ctx context.Context, userID string, s *model.EnrichmentSettings) error {
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO user_enrichment_settings (
			user_id, enable_summit_detection, enable_weather_enrichment,
			enable_stop_detection, enable_ascent_detection,
			enable_auto_naming, auto_title_display_policy, enable_lap_detection,
			climb_min_gradient_pct, climb_min_elevation_m,
			round_trip_threshold_m, ocr_invoice_prompt, ocr_gear_prompt,
			enable_lift_detection, enable_settlement_detection, enable_border_detection,
			enable_water_detection, enable_forest_detection, enable_surface_detection,
			enable_interval_detection, enable_embeddings,
			photo_preview_size, terra_incognita_radius_m,
			route_duplicate_hausdorff_m, route_duplicate_length_diff_km,
			video_clip_frames, phash_threshold_bits,
			geocode_fallback_provider, geocode_fallback_url, geocode_fallback_timeout_s,
			summit_detection_radius_m, enable_difficulty_scales,
			enable_lift_detection_osm, enable_lift_detection_heuristic,
			enable_value_auto_correction, geosearch_online_enabled
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
			$13, $14, $15, $16, $17, $18, $19, $20,
			$21, $22, $23, $24, $25, $26,
			$27, $28, $29, $30, $31,
			$32, $33, $34, $35, $36
		)
		ON CONFLICT (user_id) DO UPDATE SET
			enable_summit_detection = $2,
			enable_weather_enrichment = $3,
			enable_stop_detection = $4,
			enable_ascent_detection = $5,
			enable_auto_naming = $6,
			auto_title_display_policy = $7,
			enable_lap_detection = $8,
			climb_min_gradient_pct = $9,
			climb_min_elevation_m = $10,
			round_trip_threshold_m = $11,
			ocr_invoice_prompt = $12,
			ocr_gear_prompt = $13,
			enable_lift_detection = $14,
			enable_settlement_detection = $15,
			enable_border_detection = $16,
			enable_water_detection = $17,
			enable_forest_detection = $18,
			enable_surface_detection = $19,
			enable_interval_detection = $20,
			enable_embeddings = $21,
			photo_preview_size = $22,
			terra_incognita_radius_m = $23,
			route_duplicate_hausdorff_m = $24,
			route_duplicate_length_diff_km = $25,
			video_clip_frames = $26,
			phash_threshold_bits = $27,
			geocode_fallback_provider = $28,
			geocode_fallback_url = $29,
			geocode_fallback_timeout_s = $30,
			summit_detection_radius_m = $31,
			enable_difficulty_scales = $32,
			enable_lift_detection_osm = $33,
			enable_lift_detection_heuristic = $34,
			enable_value_auto_correction = $35,
			geosearch_online_enabled = $36`,
		userID, s.EnableSummitDetection, s.EnableWeatherEnrichment,
		s.EnableStopDetection, s.EnableAscentDetection,
		s.EnableAutoNaming, s.AutoTitleDisplayPolicy, s.EnableLapDetection, s.ClimbMinGradientPct, s.ClimbMinElevationM,
		s.RoundTripThresholdM, s.OCRInvoicePrompt, s.OCRGearPrompt,
		s.EnableLiftDetection, s.EnableSettlementDetection, s.EnableBorderDetection,
		s.EnableWaterDetection, s.EnableForestDetection, s.EnableSurfaceDetection,
		s.EnableIntervalDetection, s.EnableEmbeddings,
		s.PhotoPreviewSize, s.TerraIncognitaRadiusM,
		s.RouteDuplicateHausdorffM, s.RouteDuplicateLengthDiffKm,
		s.VideoClipFrames, s.PhashThresholdBits,
		s.GeocodeFallbackProvider, s.GeocodeFallbackURL, s.GeocodeFallbackTimeoutS,
		s.SummitDetectionRadiusM, s.EnableDifficultyScales,
		s.EnableLiftDetectionOSM, s.EnableLiftDetectionHeuristic,
		s.EnableValueAutoCorrection, s.GeosearchOnlineEnabled,
	)
	if err != nil {
		return fmt.Errorf("update enrichment settings: %w", err)
	}
	return nil
}

// GeosearchOnlineEnabled reports whether the user turned on the online place
// search. It only reads (GetEnrichmentSettings creates the row), because the
// place search asks on every search request; without a row it is off.
func (db *DB) GeosearchOnlineEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := db.Pool.QueryRow(ctx,
		`SELECT geosearch_online_enabled FROM user_enrichment_settings WHERE user_id = $1`, userID,
	).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("geosearch online setting: %w", err)
	}
	return enabled, nil
}
