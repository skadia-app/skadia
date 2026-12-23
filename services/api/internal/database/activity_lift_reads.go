package database

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ActivityLiftSettings is the stored configuration of one visible activity.
// A missing visible settings row uses the schema defaults without writing it.
type ActivityLiftSettings struct {
	Enabled           bool
	OSM               bool
	Heuristic         bool
	OSMOverride       *bool
	HeuristicOverride *bool
}

func (db *DB) GetOwnedActivityLiftSettings(ctx context.Context, userID, activityID string) (ActivityLiftSettings, error) {
	var result ActivityLiftSettings
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := db.withRequestTxOptions(ctx, userID, opts, activityID, func(tx pgx.Tx, accountID string) error {
		err := tx.QueryRow(ctx, `
            SELECT COALESCE(s.enable_lift_detection, true),
                   COALESCE(s.enable_lift_detection_osm, true),
                   COALESCE(s.enable_lift_detection_heuristic, true),
                   a.lift_detection_osm_override, a.lift_detection_heuristic_override
            FROM public.activities AS a
            LEFT JOIN public.user_enrichment_settings AS s ON s.user_id = a.user_id
            WHERE a.id = $1 AND a.user_id = $2`, activityID, accountID).
			Scan(&result.Enabled, &result.OSM, &result.Heuristic, &result.OSMOverride, &result.HeuristicOverride)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrActivityNotFound
		}
		return err
	})
	if err != nil {
		return ActivityLiftSettings{}, err
	}
	return result, nil
}
