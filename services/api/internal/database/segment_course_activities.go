package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var ErrCourseCursor = errors.New("invalid course activity cursor")

type CourseActivity struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	StartedAt time.Time `json:"started_at"`
	Timezone  *string   `json:"timezone"`
	SportType string    `json:"sport_type"`
	Device    *string   `json:"device"`
}

var courseOrder = newActivityListOrder("started_at", "desc")

func (a CourseActivity) Cursor() string {
	return courseOrder.cursor(&model.Activity{StartedAt: a.StartedAt, ID: a.ID})
}

// Read the endpoints and the line from the same version as the editability check.
func (db *DB) EditableCourse(ctx context.Context, id, user string) (SegmentEndpoints, []byte, error) {
	var ep SegmentEndpoints
	var line []byte
	err := pgx.BeginTxFunc(ctx, db.Pool, requestReadSnapshot, func(tx pgx.Tx) error {
		state, err := readSegmentEditState(ctx, tx, id, user, false, nil)
		if err != nil {
			return err
		}
		if state.token == "" {
			return ErrSegmentNotFound
		}
		if state.courseLockedReason != "" {
			return SegmentCourseLocked(state.courseLockedReason)
		}
		return tx.QueryRow(ctx, `SELECT `+segmentEndpointColumns+`, ST_AsBinary(track)
   FROM segments s `+activeSegmentCourseVersionLateral("JOIN", "s.id", "s.course_kind", "NOW()", "track")+`
   WHERE s.id=$1 AND s.created_by=$2 AND `+accesssql.AccountNotDeletedSQL("s.created_by"), id, user).Scan(&ep.StartLat, &ep.StartLng, &ep.EndLat, &ep.EndLng, &ep.LengthM, &line)
	})
	return ep, line, err
}

// Keep the indexable overlap check separate from the planar intersection.
// A track's bounding box alone can cover a wide area the rider never visited.
func intersectsCourseEndSQL(box string) string {
	wrapped := segmentNearWrappedBoxSQL(box)
	return segmentNearBoxesSQL("t.track_full", box, wrapped) +
		" AND (ST_Intersects(t.track_full," + box + ") OR ST_Intersects(t.track_full," + wrapped + "))"
}

// The full track only narrows the search. If it is unavailable, inspect the
// effective samples directly, just as for every other candidate.
func (db *DB) CourseCandidates(ctx context.Context, user, cursor string, ep SegmentEndpoints, limit int) ([]CourseActivity, error) {
	boundary, args := courseOrder.after(cursor, 6)
	if cursor != "" && boundary == "" {
		return nil, ErrCourseCursor
	}
	args = append([]any{user, ep.StartLng, ep.StartLat, ep.EndLng, ep.EndLat}, args...)
	args = append(args, limit)
	rows, err := db.Pool.Query(ctx, fmt.Sprintf(`
 WITH ends AS MATERIALIZED (
   SELECT `+segmentNearBoxSQL("ST_SetSRID(ST_MakePoint($2,$3),4326)")+` AS entry_box,
          `+segmentNearBoxSQL("ST_SetSRID(ST_MakePoint($4,$5),4326)")+` AS exit_box
 )
 SELECT a.id, COALESCE(`+ActivityDisplayTitleSQL("a")+`,''), a.started_at, a.timezone, COALESCE(a.sport_type,''), `+deviceNameSelect+`
 FROM activities a `+deviceNameJoin+` AND rd.user_id=a.user_id
 WHERE a.user_id=$1 AND a.is_indoor IS NOT TRUE AND a.is_virtual IS NOT TRUE
 AND `+NotFusionSourceSQL("a")+` AND NOT `+multisportParentSQL+`
 AND (NOT EXISTS (SELECT 1 FROM activity_tracks t WHERE t.activity_id=a.id AND t.track_full IS NOT NULL)
   OR EXISTS (SELECT 1 FROM activity_tracks t CROSS JOIN ends
    WHERE t.activity_id=a.id AND t.track_full IS NOT NULL
      AND `+intersectsCourseEndSQL("ends.entry_box")+`
      AND `+intersectsCourseEndSQL("ends.exit_box")+`))
 %s ORDER BY a.started_at DESC, a.id DESC LIMIT $%d`, boundary, len(args)), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[CourseActivity])
}

var coursePositionLoad = measurementLoad("SELECT time, lat, lng")

// GetEffectiveGPSStream derives speed and distance but never changes positions.
// Keep its window, fallback and tie ordering, reading only the three fields we
// need through the same owner-bound view as the editor. Count null rows before
// filtering them so a window without GPS never falls back to trimmed points.
func (db *DB) OwnedCoursePositions(ctx context.Context, user, id string) ([]GPSStreamPoint, error) {
	var points []GPSStreamPoint
	err := db.withOwnedActivityMeasurementTx(ctx, user, id, "self", func(tx pgx.Tx, root string) error {
		src, err := loadEffectiveStreamSource(ctx, tx, root)
		if err != nil {
			return err
		}
		points = make([]GPSStreamPoint, 0, src.PointCountHint)
		_, err = queryEffectiveRows(ctx, tx, coursePositionLoad, src, func() { points = points[:0] }, func(rows pgx.Rows) error {
			var at time.Time
			var lat, lng *float64
			if err := rows.Scan(&at, &lat, &lng); err != nil {
				return err
			}
			if lat != nil && lng != nil {
				points = append(points, GPSStreamPoint{Time: at, Lat: *lat, Lng: *lng})
			}
			return nil
		})
		return err
	})
	return points, err
}
