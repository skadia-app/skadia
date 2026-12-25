package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The stored track holds the part of the recording an activity shows after its
// trims and splits; activity_streams keeps the whole recording. Everything
// that writes a track starts with beginTrackWriteTx, so the rule holds for all
// of them (TestEveryActivityTrackWriterFollowsTheEditWindow).

// trackWrite is a started write of the track of one activity.
type trackWrite struct {
	activityID string
	// window is the shown part of the recording, open unless edited.
	window editor.Window
	edited bool
	// retired: efforts outside the window were superseded.
	retired bool
}

// beginTrackWriteTx prepares tx for writing the track of an activity. It takes
// the locks in their common order (activity, zones, efforts, track row) and
// retires the efforts outside the shown part before that part changes. A stored
// trim or split that cannot be read is an error: the track must not show too
// much.
func beginTrackWriteTx(ctx context.Context, tx pgx.Tx, activityID string) (trackWrite, error) {
	w := trackWrite{activityID: activityID}
	var userID string
	err := tx.QueryRow(ctx, `SELECT user_id::text FROM activities WHERE id = $1`, activityID).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, nil
	}
	if err != nil {
		return w, fmt.Errorf("load owner of track: %w", err)
	}
	if err := LockSegmentEffortReplacementTx(ctx, tx, activityID, userID); err != nil {
		return w, err
	}
	if w.window, w.edited, err = ActivityEditWindow(ctx, tx, activityID, userID); err != nil {
		return w, err
	}
	if w.edited {
		if w.retired, err = retireEffortsOutsideWindowTx(ctx, tx, activityID, userID, w.window); err != nil {
			return w, err
		}
	}
	return w, lockTrackRow(ctx, tx, activityID)
}

// EditWindowSQL returns the bounds of w as conditions on the column time, to
// follow other conditions, and args with their values appended.
func EditWindowSQL(w editor.Window, args []any) (string, []any) {
	var cond string
	if w.From != nil {
		args = append(args, *w.From)
		cond += ` AND time >= $` + strconv.Itoa(len(args))
	}
	if w.To != nil {
		args = append(args, *w.To)
		cond += ` AND time <= $` + strconv.Itoa(len(args))
	}
	return cond, args
}

// storeFromStreamsTx builds the 1 Hz track from the shown stream points. With
// fewer than two positions it stores none and leaves an existing one alone.
func (w trackWrite) storeFromStreamsTx(ctx context.Context, tx pgx.Tx) error {
	bounds, args := EditWindowSQL(w.window, []any{w.activityID})
	_, err := tx.Exec(ctx, `
		WITH pts AS (
			SELECT ST_SetSRID(ST_MakePoint(lng, lat), 4326) AS geom,
			       time AS ts
			FROM activity_streams
			WHERE activity_id = $1
			  AND lat IS NOT NULL AND lng IS NOT NULL`+bounds+`
			ORDER BY time
		),
		track AS (
			SELECT ST_MakeLine(geom ORDER BY ts) AS full_track,
			       COUNT(*) AS cnt
			FROM pts
			HAVING COUNT(*) >= 2
		)
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count, is_high_rate, track_public)
		SELECT $1, full_track,
		       ST_Simplify(full_track, 0.0001),
		       ST_Envelope(ST_Expand(full_track, 0.0000001)),
		       cnt,
		       false,
		       `+maskedTrackSQL("full_track")+`
		FROM track
		ON CONFLICT (activity_id) DO UPDATE SET
		    track_full = EXCLUDED.track_full,
		    track_simplified = EXCLUDED.track_simplified,
		    bbox = EXCLUDED.bbox,
		    point_count = EXCLUDED.point_count,
		    is_high_rate = false,
		    track_public = EXCLUDED.track_public`, args...)
	if err != nil {
		return fmt.Errorf("build track from streams: %w", err)
	}
	return refreshEffortZonesOfActivityTx(ctx, tx, w.activityID)
}

// storePointsTx stores points, which lie in the shown part, as the track.
func (w trackWrite) storePointsTx(ctx context.Context, tx pgx.Tx, points []model.TrackPoint, isHighRate bool) error {
	ls := geo.LineStringFromLatLng(points, func(p model.TrackPoint) (float64, float64) {
		return p.Lat, p.Lng
	})
	ewkb, err := geo.MarshalEWKB(ls, 4326)
	if err != nil {
		return fmt.Errorf("marshal track ewkb: %w", err)
	}
	if _, err := tx.Exec(ctx, `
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
		w.activityID, ewkb, len(points), isHighRate,
	); err != nil {
		return fmt.Errorf("insert track: %w", err)
	}
	return refreshEffortZonesOfActivityTx(ctx, tx, w.activityID)
}

// rebuildTx builds the 1 Hz track from the shown stream points, or removes the
// track, has_gps and the endpoints if fewer than two have a position. It
// returns whether there is a track.
func (w trackWrite) rebuildTx(ctx context.Context, tx pgx.Tx) (bool, error) {
	// Bounded by the stored stream time range when that is valid
	// (loadActivityStreamRows); without rows the count is 0.
	var gpsCount int
	bounds, args := EditWindowSQL(w.window, []any{w.activityID})
	if err := loadActivityStreamRows(ctx, tx, w.activityID, `
		SELECT COUNT(*)
		FROM activity_streams
		WHERE activity_id = $1 AND lat IS NOT NULL AND lng IS NOT NULL`+bounds, ``,
		args[1:], nil, func() { gpsCount = 0 },
		func(rows pgx.Rows) error { return rows.Scan(&gpsCount) }); err != nil {
		return false, fmt.Errorf("rebuild activity track count: %w", err)
	}
	if gpsCount >= 2 {
		return true, w.storeFromStreamsTx(ctx, tx)
	}
	if err := deleteTrack(ctx, tx, w.activityID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activities
		SET has_gps = false, start_location = NULL, end_location = NULL
		WHERE id = $1
	`, w.activityID); err != nil {
		return false, fmt.Errorf("rebuild activity track clear has_gps: %w", err)
	}
	return false, refreshEffortZonesOfActivityTx(ctx, tx, w.activityID)
}

// rebuildWithColumnsTx is rebuildTx followed by syncTrackColumns.
func (w trackWrite) rebuildWithColumnsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	hasTrack, err := w.rebuildTx(ctx, tx)
	if err != nil || !hasTrack {
		return err
	}
	return syncTrackColumns(ctx, tx, w.activityID, userID)
}

// storeHighRateTx stores the shown part of line, a track with sub-second
// vertices, and reports whether that was possible (spliceHighRateTrack). after
// is the stored recording. line was made from the positions of one of the
// recordings in before; the first that fits decides.
func (w trackWrite) storeHighRateTx(ctx context.Context, tx pgx.Tx, line orb.LineString, after []editor.StreamPoint, before ...[]editor.StreamPoint) (bool, error) {
	shown := positionsInside(after, w.window)
	for _, b := range before {
		if track := spliceHighRateTrack(line, b, shown); track != nil {
			return true, w.storePointsTx(ctx, tx, track, true)
		}
	}
	return false, nil
}

// positionsInside returns the recording without its positions outside w.
func positionsInside(recording []editor.StreamPoint, w editor.Window) []editor.StreamPoint {
	out := slices.Clone(recording)
	for i := range out {
		if !w.Contains(out[i].Time) {
			out[i].Lat, out[i].Lng = nil, nil
		}
	}
	return out
}

// highRateTrackTx returns the stored track of an activity of userID if it has
// sub-second vertices, else nil.
func highRateTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string) (orb.LineString, error) {
	// WKB retains the exact doubles shared by the stream and the imported
	// geometry. The rounded coordinates of the map response cannot do this.
	var wkb []byte
	if err := tx.QueryRow(ctx, `
		SELECT CASE WHEN t.is_high_rate THEN ST_AsBinary(t.track_full) END
		FROM activities a LEFT JOIN activity_tracks t ON t.activity_id = a.id
		WHERE a.id = $1 AND a.user_id = $2`, activityID, userID).Scan(&wkb); err != nil {
		return nil, fmt.Errorf("load track: %w", err)
	}
	if len(wkb) == 0 {
		return nil, nil
	}
	geom, err := geo.UnmarshalWKB(wkb)
	if err != nil {
		return nil, fmt.Errorf("decode track: %w", err)
	}
	line, _ := geom.(orb.LineString)
	return line, nil
}

func recordedPositions(streams []model.StreamPoint) []editor.StreamPoint {
	points := make([]editor.StreamPoint, len(streams))
	for i, p := range streams {
		points[i] = editor.StreamPoint{Time: p.Time, Lat: p.Lat, Lng: p.Lng}
	}
	return points
}

// recordingPositionsTx returns time and position of every stored stream point.
func recordingPositionsTx(ctx context.Context, tx pgx.Tx, activityID string) ([]editor.StreamPoint, error) {
	var points []editor.StreamPoint
	if err := loadActivityStreamRows(ctx, tx, activityID, `
		SELECT time, lat, lng FROM activity_streams WHERE activity_id = $1`, ` ORDER BY time`,
		nil, nil, func() { points = nil },
		func(rows pgx.Rows) error {
			var p editor.StreamPoint
			if err := rows.Scan(&p.Time, &p.Lat, &p.Lng); err != nil {
				return err
			}
			points = append(points, p)
			return nil
		}); err != nil {
		return nil, fmt.Errorf("load recorded positions: %w", err)
	}
	return points, nil
}

// TrackSource is the stored track a changed track is cut from: that of
// ActivityID, which showed Window of the recording.
type TrackSource struct {
	ActivityID string
	Window     editor.Window
}

// FollowEditWindowTx belongs to every change of the part of the recording an
// activity shows. It runs in the same transaction, after the trims and splits
// are stored: the track follows at once, and the background job is queued for
// everything that depends on it. The caller holds the stream lock.
func (db *DB) FollowEditWindowTx(ctx context.Context, tx pgx.Tx, activityID, userID string, from TrackSource) error {
	if err := rebuildShownTrackTx(ctx, tx, activityID, userID, from); err != nil {
		return err
	}
	return queueTrackRebuildTx(ctx, tx, activityID, userID)
}

// RebuildShownTrack brings the stored track of an activity in line with its
// trims and splits and keeps the sub-second vertices of the shown part.
func (db *DB) RebuildShownTrack(ctx context.Context, activityID, userID string) error {
	return db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		window, _, err := ActivityEditWindow(ctx, tx, activityID, userID)
		if err != nil {
			return err
		}
		return rebuildShownTrackTx(ctx, tx, activityID, userID, TrackSource{ActivityID: activityID, Window: window})
	})
}

// rebuildShownTrackTx cuts the sub-second vertices of the shown part out of the
// track of from if that covers it, and otherwise builds the 1 Hz track. An
// older track can still show the whole recording. The columns of the activity
// that describe the track follow.
func rebuildShownTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string, from TrackSource) error {
	w, err := beginTrackWriteTx(ctx, tx, activityID)
	if err != nil {
		return err
	}
	line, err := highRateTrackTx(ctx, tx, from.ActivityID, userID)
	if err != nil {
		return err
	}
	if line != nil {
		recording, err := recordingPositionsTx(ctx, tx, from.ActivityID)
		if err != nil {
			return err
		}
		before := [][]editor.StreamPoint{recording}
		if !slices.ContainsFunc(recording, func(p editor.StreamPoint) bool {
			return w.window.Contains(p.Time) && !from.Window.Contains(p.Time)
		}) {
			before = slices.Insert(before, 0, positionsInside(recording, from.Window))
		}
		stored, err := w.storeHighRateTx(ctx, tx, line, recording, before...)
		if err != nil {
			return err
		}
		if stored {
			return syncTrackColumns(ctx, tx, activityID, userID)
		}
	}
	return w.rebuildWithColumnsTx(ctx, tx, userID)
}
