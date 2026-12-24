package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) InsertTrack(ctx context.Context, activityID string, trackPoints []model.TrackPoint) error {
	return db.InsertTrackWithRate(ctx, activityID, trackPoints, false)
}

// InsertTrackWithRate stores the activity track geometry and records whether
// track_full contains sub-second high-rate GPS vertices beyond 1 Hz streams.
func (db *DB) InsertTrackWithRate(ctx context.Context, activityID string, trackPoints []model.TrackPoint, isHighRate bool) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return insertTrack(ctx, tx, activityID, trackPoints, isHighRate)
	})
}

// InsertTrackTx is InsertTrack within a caller-managed transaction.
func (db *DB) InsertTrackTx(ctx context.Context, tx pgx.Tx, activityID string, trackPoints []model.TrackPoint) error {
	return insertTrack(ctx, tx, activityID, trackPoints, false)
}

// InsertTrackWithRateTx is InsertTrackWithRate within a caller-managed transaction.
func (db *DB) InsertTrackWithRateTx(ctx context.Context, tx pgx.Tx, activityID string, trackPoints []model.TrackPoint, isHighRate bool) error {
	return insertTrack(ctx, tx, activityID, trackPoints, isHighRate)
}

// ReplaceTrackTx updates the geometry and its privacy mask in the same
// transaction as the stream rewrite, including removal for non-GPS files.
func (db *DB) ReplaceTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string, data *model.ActivityData) error {
	// Point geofences and sun elevation use the stored endpoints, not
	// track_full. Retire the previous file's points in this transaction too.
	tag, err := tx.Exec(ctx, `
		UPDATE activities SET
		    rule_unavailable_sources = array_remove(rule_unavailable_sources, 'track'),
		    start_location = CASE WHEN $3::boolean AND $4::float8 BETWEEN -90 AND 90 AND $5::float8 BETWEEN -180 AND 180
		        AND ($4<>0 OR $5<>0) THEN ST_SetSRID(ST_MakePoint($5, $4), 4326) END,
		    end_location = CASE WHEN $3 AND $6::float8 BETWEEN -90 AND 90 AND $7::float8 BETWEEN -180 AND 180
		        AND ($6<>0 OR $7<>0) THEN ST_SetSRID(ST_MakePoint($7, $6), 4326) END
		WHERE id=$1 AND user_id=$2`, activityID, userID, data.HasGPS, data.StartLat, data.StartLng, data.EndLat, data.EndLng)
	if err != nil {
		return fmt.Errorf("replace track endpoints: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	if err := db.DeleteTrackTx(ctx, tx, activityID); err != nil {
		return err
	}
	return db.InsertTrackWithRateTx(ctx, tx, activityID, data.TrackPoints, data.HasHighRateTrack)
}

// insertTrack stores the track together with its privacy mask. The points are
// stored already.
func insertTrack(ctx context.Context, tx pgx.Tx, activityID string, trackPoints []model.TrackPoint, isHighRate bool) error {
	if len(trackPoints) < 2 {
		return refreshEffortZonesOfActivityTx(ctx, tx, activityID)
	}

	ls := geo.LineStringFromLatLng(trackPoints, func(p model.TrackPoint) (float64, float64) {
		return p.Lat, p.Lng
	})
	ewkb, err := geo.MarshalEWKB(ls, 4326)
	if err != nil {
		return fmt.Errorf("marshal track ewkb: %w", err)
	}

	if err := lockTrackRow(ctx, tx, activityID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		WITH g AS (SELECT ST_GeomFromEWKB($2) AS geom)
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count, is_high_rate, track_public)
			SELECT $1, g.geom, ST_Simplify(g.geom, 0.0001), ST_Envelope(ST_Expand(g.geom, 0.0000001)), $3, $4, `+maskedTrackSQL("g.geom")+`
		FROM g
		ON CONFLICT (activity_id) DO UPDATE SET
			track_full       = EXCLUDED.track_full,
			track_simplified = EXCLUDED.track_simplified,
			bbox             = EXCLUDED.bbox,
			point_count      = EXCLUDED.point_count,
			is_high_rate     = EXCLUDED.is_high_rate,
			track_public     = EXCLUDED.track_public`,
		activityID, ewkb, len(trackPoints), isHighRate,
	)
	if err != nil {
		return fmt.Errorf("insert track: %w", err)
	}
	return refreshEffortZonesOfActivityTx(ctx, tx, activityID)
}

// DeleteTrack removes the track geometry for an activity.
func (db *DB) DeleteTrack(ctx context.Context, activityID string) error {
	return deleteTrack(ctx, db.Pool, activityID)
}

// DeleteTrackTx is DeleteTrack within a caller-managed transaction.
func (db *DB) DeleteTrackTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	return deleteTrack(ctx, tx, activityID)
}

func deleteTrack(ctx context.Context, q Querier, activityID string) error {
	_, err := q.Exec(ctx, `DELETE FROM activity_tracks WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete track: %w", err)
	}
	return nil
}

// GetActivityStartEnd returns [startLat, startLon, endLat, endLon] for an activity.
func (db *DB) GetActivityStartEnd(ctx context.Context, activityID, userID string) ([4]float64, error) {
	var coords [4]float64
	err := db.Pool.QueryRow(ctx, `
		SELECT ST_Y(start_location), ST_X(start_location),
		       ST_Y(end_location), ST_X(end_location)
		FROM activities WHERE id = $1 AND user_id = $2
		AND start_location IS NOT NULL AND end_location IS NOT NULL`,
		activityID, userID).Scan(&coords[0], &coords[1], &coords[2], &coords[3])
	return coords, err
}
