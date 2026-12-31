package enrichment

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/climbs"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// enrichStreamAscents replaces the stored climbs of the activity by those of
// its stream (climbs.Detect), with the thresholds of the user. It stores the
// climbs ridden in a lift as well: which lifts count can change at any time, so
// the readers leave them out (loadOwnClimbs in the database package).
func enrichStreamAscents(ctx context.Context, db *database.DB, userID, activityID string, stream []EnrichmentStreamPoint) error {
	limits, err := database.LoadClimbThresholds(ctx, db.Pool, userID)
	if err != nil {
		return fmt.Errorf("ascents: %w", err)
	}
	var sportType string
	if err := db.Pool.QueryRow(ctx, "SELECT sport_type FROM activities WHERE id = $1", activityID).Scan(&sportType); err != nil {
		return fmt.Errorf("ascents: load sport: %w", err)
	}

	points := make([]climbs.Point, len(stream))
	for i, p := range stream {
		points[i] = climbs.Point{Time: p.Time, DistanceM: p.DistanceM, AltitudeM: p.AltitudeM}
	}
	found := climbs.Detect(points, limits, sport.SegmentGroup(sportType))

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ascents: begin transaction: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		"DELETE FROM activity_climbs WHERE activity_id = $1",
		activityID,
	); err != nil {
		return fmt.Errorf("ascents: delete existing climbs: %w", err)
	}
	for _, c := range found {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_climbs
			    (activity_id, climb_number, start_distance_m, end_distance_m,
			     length_m, elevation_gain_m, avg_gradient_pct, max_gradient_pct,
			     category, sport_class)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`, activityID, c.ClimbNumber,
			c.StartDistanceM, c.EndDistanceM, c.LengthM, c.ElevationGainM,
			c.AvgGradientPct, c.MaxGradientPct, c.Category, c.SportClass,
		); err != nil {
			return fmt.Errorf("ascents: insert climb %d: %w", c.ClimbNumber, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("ascents: commit climbs: %w", err)
	}

	slog.Info("ascents: enrichment complete",
		"activity_id", activityID,
		"climbs", len(found),
	)
	return nil
}
