package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/editor"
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

// ReplaceTrackTx updates the geometry and its privacy mask in the same
// transaction as the stream rewrite, including removal for non-GPS files. data
// is a whole recording; a trimmed or split activity gets its part of it.
func (db *DB) ReplaceTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string, data *model.ActivityData) error {
	return db.ReplaceTrackWithinTx(ctx, tx, activityID, userID, data, activitytime.Window{})
}

// ReplaceTrackWithinTx also bounds the high-rate positions by the part stored
// in the streams. Older splits may lack the part's end in the edit log.
func (db *DB) ReplaceTrackWithinTx(ctx context.Context, tx pgx.Tx, activityID, userID string, data *model.ActivityData, bounds activitytime.Window) error {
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
	w, err := beginTrackWriteTx(ctx, tx, activityID)
	if err != nil {
		return err
	}
	if err := deleteTrack(ctx, tx, activityID); err != nil {
		return err
	}
	var recording []editor.StreamPoint
	if w.edited && data.HasHighRateTrack {
		w.window = w.window.Within(bounds)
		recording = recordedPositions(data.Streams)
	}
	if err := w.insertTx(ctx, tx, data.TrackPoints, data.HasHighRateTrack, recording); err != nil || !w.edited {
		return err
	}
	return syncTrackColumns(ctx, tx, activityID, userID)
}

// insertTrack stores the track of a whole recording whose points are stored
// already, together with its privacy mask. The points of a track have no time:
// for a trimmed or split activity the shown part comes from the stored points.
func insertTrack(ctx context.Context, tx pgx.Tx, activityID string, trackPoints []model.TrackPoint, isHighRate bool) error {
	w, err := beginTrackWriteTx(ctx, tx, activityID)
	if err != nil {
		return err
	}
	return w.insertTx(ctx, tx, trackPoints, isHighRate, nil)
}

// insertTx stores the shown part of trackPoints, which were made from the points
// in recording, or from the stored ones if it is nil. A part that was split off
// stores only its own.
func (w trackWrite) insertTx(ctx context.Context, tx pgx.Tx, trackPoints []model.TrackPoint, isHighRate bool, recording []editor.StreamPoint) error {
	if !w.edited {
		if len(trackPoints) < 2 {
			return refreshEffortZonesOfActivityTx(ctx, tx, w.activityID)
		}
		return w.storePointsTx(ctx, tx, trackPoints, isHighRate)
	}
	if isHighRate {
		if recording == nil {
			var err error
			if recording, err = recordingPositionsTx(ctx, tx, w.activityID); err != nil {
				return err
			}
		}
		line := geo.LineStringFromLatLng(trackPoints, func(p model.TrackPoint) (float64, float64) {
			return p.Lat, p.Lng
		})
		if stored, err := w.storeHighRateTx(ctx, tx, line, recording, recording); err != nil || stored {
			return err
		}
	}
	_, err := w.rebuildTx(ctx, tx)
	return err
}

// DeleteTrack removes the track geometry for an activity.
func (db *DB) DeleteTrack(ctx context.Context, activityID string) error {
	return deleteTrack(ctx, db.Pool, activityID)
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
