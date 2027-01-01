package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

const (
	// photoPointDistance is how far in time a track point may be from a photo
	// to stand for the place where the photo was taken.
	photoPointDistance = time.Minute
	// photoGapLengthM is how far apart the ends of a gap in the track may be,
	// so that a photo from the gap was taken near them.
	photoGapLengthM = 100
)

// PhotoActivity is what an activity says about the time of its photos.
type PhotoActivity struct {
	TimeZone string // as stored, which can be empty or unknown
	Window   activitytime.Window
}

// GetPhotoActivity returns the activity of the user that a photo belongs to,
// or ErrActivityNotFound.
func (db *DB) GetPhotoActivity(ctx context.Context, userID, activityID string) (PhotoActivity, error) {
	var activity PhotoActivity
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var start time.Time
		var end *time.Time
		var elapsed *int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(timezone, ''), started_at, ended_at, elapsed_time_s
			FROM activities WHERE id = $1 AND user_id = $2`, activityID, userID).
			Scan(&activity.TimeZone, &start, &end, &elapsed); err != nil {
			return err
		}
		activity.Window, _ = activitytime.Stored(start, end, elapsed, nil)
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PhotoActivity{}, ErrActivityNotFound
	}
	if err != nil {
		return PhotoActivity{}, fmt.Errorf("get activity of a photo: %w", err)
	}
	return activity, nil
}

// PhotoPlace is where a photo was taken.
type PhotoPlace struct{ Lat, Lng float64 }

// EstimatePhotoPlace returns where the track of the user's activity was at the
// given time, or nil if the track does not tell: no point is near that time,
// and the track went on somewhere else after the gap. Only the shown part of
// the track counts. A multisport activity has no track of its own, so the
// tracks of its legs count. Other recordings of the same outing do not, as
// they can show a part that was cut off here.
func (db *DB) EstimatePhotoPlace(ctx context.Context, userID, activityID string, at time.Time) (*PhotoPlace, error) {
	var before, after *trackPoint
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) (err error) {
		before, after, err = photoPointsAround(ctx, tx, userID, activityID, at)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("estimate place of a photo: %w", err)
	}
	nearest := before
	if before == nil || after != nil && after.at.Sub(at) < at.Sub(before.at) {
		nearest = after
	}
	if nearest == nil {
		return nil, nil
	}
	inShortGap := before != nil && after != nil &&
		geo.DistanceHaversine(before.Lat, before.Lng, after.Lat, after.Lng) <= photoGapLengthM
	if nearest.at.Sub(at).Abs() > photoPointDistance && !inShortGap {
		return nil, nil
	}
	return &nearest.PhotoPlace, nil
}

// photoPointsAround returns the last shown point up to the given time and the
// first one from then on, each nil if there is none.
func photoPointsAround(ctx context.Context, tx pgx.Tx, userID, activityID string, at time.Time) (before, after *trackPoint, err error) {
	recordings, err := photoRecordings(ctx, tx, userID, activityID)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range recordings {
		earlier, err := photoTrackPoint(ctx, tx, userID, id, at, false)
		if err != nil {
			return nil, nil, err
		}
		if earlier != nil && (before == nil || earlier.at.After(before.at)) {
			before = earlier
		}
		later, err := photoTrackPoint(ctx, tx, userID, id, at, true)
		if err != nil {
			return nil, nil, err
		}
		if later != nil && (after == nil || later.at.Before(after.at)) {
			after = later
		}
	}
	return before, after, nil
}

// photoRecordings returns the activities whose tracks show where the activity
// went: its legs, or itself if it has none.
func photoRecordings(ctx context.Context, tx pgx.Tx, userID, activityID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND a.parent_id = $2 AND `+multisportParentIDSQL+` IS NOT NULL`, userID, activityID)
	if err != nil {
		return nil, err
	}
	legs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(legs) > 0 {
		return legs, err
	}
	return []string{activityID}, nil
}

type trackPoint struct {
	PhotoPlace
	at time.Time
}

// photoTrackPoint returns the last shown point of the user's activity with a
// position up to the given time, or the first one from then on if later is
// set. It returns nil if there is none.
func photoTrackPoint(ctx context.Context, tx pgx.Tx, userID, activityID string, at time.Time, later bool) (*trackPoint, error) {
	side, order := "<=", "DESC"
	if later {
		side, order = ">=", "ASC"
	}
	var found *trackPoint
	err := loadActivityStreamRows(ctx, tx, activityID, `
		SELECT s.time, s.lat, s.lng FROM activity_streams s
		WHERE s.activity_id = $1 AND s.lat IS NOT NULL AND s.lng IS NOT NULL AND s.time `+side+` $2::timestamptz
		  AND EXISTS (SELECT 1 FROM activities a WHERE a.id = s.activity_id AND a.user_id = $3 AND `+ShownPointSQL("a", "s.time")+`)`, `
		ORDER BY s.time `+order+` LIMIT 1`,
		[]any{at, userID}, nil, func() { found = nil },
		func(rows pgx.Rows) error {
			var p trackPoint
			if err := rows.Scan(&p.at, &p.Lat, &p.Lng); err != nil {
				return err
			}
			found = &p
			return nil
		})
	return found, err
}
