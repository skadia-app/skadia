package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/climbs"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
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

// loadOwnClimbs returns the climbs of the activities without those ridden in a
// lift that counts, by activity. Lifts stay in an activity that counts them
// (keepsLiftsSQL), as in its distance and its best efforts. The stored climbs
// contain them, so a later decision about a lift applies at once.
func loadOwnClimbs(ctx context.Context, q Querier, activityIDs []string) (map[string][]model.Climb, error) {
	found, err := loadStoredClimbs(ctx, q, activityIDs)
	if err != nil {
		return nil, err
	}
	climbing := make([]string, 0, len(found))
	for id := range found {
		climbing = append(climbing, id)
	}
	rows, err := q.Query(ctx, `
		SELECT a.id, a.user_id, a.sport_type
		FROM public.activities a`+outingParentJoinSQL+`
		WHERE a.id = ANY($1::uuid[]) AND COALESCE(a.lift_count, 0) > 0 AND `+keepsLiftsSQL+` IS NOT TRUE`, climbing)
	if err != nil {
		return nil, fmt.Errorf("load activities with lifts: %w", err)
	}
	type owner struct{ ID, UserID, SportType string }
	withLifts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owner])
	if err != nil {
		return nil, fmt.Errorf("load activities with lifts: %w", err)
	}
	if len(withLifts) == 0 {
		return found, nil
	}

	ids := make([]string, len(withLifts))
	for i, a := range withLifts {
		ids[i] = a.ID
	}
	lifts, err := loadCountedLifts(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	sources, err := LoadEffectiveStreamSources(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	limits := make(map[string]climbs.Thresholds)
	for _, a := range withLifts {
		if len(lifts[a.ID]) == 0 {
			continue
		}
		if _, ok := limits[a.UserID]; !ok {
			if limits[a.UserID], err = LoadClimbThresholds(ctx, q, a.UserID); err != nil {
				return nil, err
			}
		}
		stream, err := GetEffectiveStreamPointsLightweightOn(ctx, q, sources[a.ID])
		if err != nil {
			return nil, err
		}
		points := make([]climbs.Point, len(stream))
		for i, p := range stream {
			points[i] = climbs.Point{Time: p.Time, DistanceM: p.DistanceM, AltitudeM: p.AltitudeM}
		}
		found[a.ID] = climbs.OutsideLifts(found[a.ID], points, bestefforts.AssistedSteps(stream, lifts[a.ID]),
			limits[a.UserID], sport.SegmentGroup(a.SportType))
	}
	return found, nil
}

// loadStoredClimbs returns the detected climbs in order, by activity.
func loadStoredClimbs(ctx context.Context, q Querier, activityIDs []string) (map[string][]model.Climb, error) {
	rows, err := q.Query(ctx, `
		SELECT activity_id, id, climb_number, start_distance_m, end_distance_m, length_m,
		       elevation_gain_m, avg_gradient_pct, max_gradient_pct,
		       COALESCE(category, ''), sport_class
		FROM public.activity_climbs
		WHERE activity_id = ANY($1::uuid[])
		ORDER BY activity_id, climb_number`, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("get activity climbs: %w", err)
	}
	found := make(map[string][]model.Climb)
	var id string
	var c model.Climb
	_, err = pgx.ForEachRow(rows, []any{
		&id, &c.ID, &c.ClimbNumber, &c.StartDistanceM, &c.EndDistanceM,
		&c.LengthM, &c.ElevationGainM, &c.AvgGradientPct, &c.MaxGradientPct,
		&c.Category, &c.SportClass,
	}, func() error {
		found[id] = append(found[id], c)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan activity climb: %w", err)
	}
	return found, nil
}
