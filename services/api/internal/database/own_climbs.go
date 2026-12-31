package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/climbs"
)

// LoadClimbThresholds returns the limits the user set for the detection of
// climbs. Missing and zero values mean the default.
func LoadClimbThresholds(ctx context.Context, q Querier, userID string) (climbs.Thresholds, error) {
	limits := climbs.DefaultThresholds()
	var gradientPct, elevationM *float64
	err := q.QueryRow(ctx, `
		SELECT climb_min_gradient_pct, climb_min_elevation_m
		FROM public.user_enrichment_settings
		WHERE user_id = $1`, userID).Scan(&gradientPct, &elevationM)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return limits, fmt.Errorf("load climb thresholds: %w", err)
	}
	if gradientPct != nil && *gradientPct > 0 {
		limits.MinGradientPct = *gradientPct
	}
	if elevationM != nil && *elevationM > 0 {
		limits.MinElevationM = *elevationM
	}
	return limits, nil
}
