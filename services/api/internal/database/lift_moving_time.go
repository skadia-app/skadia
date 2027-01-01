package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// GetLiftMovingTime returns the seconds of the lifts of the activity that count
// which its moving time contains. This is not the duration of the lifts, and it
// depends on what the moving time is: a device timer runs while the lift stands
// still but not while the recording is paused, and a moving time from the
// movement is the other way round.
func (db *DB) GetLiftMovingTime(ctx context.Context, activity *model.Activity) (int, error) {
	counted, err := loadCountedLifts(ctx, db.Pool, []string{activity.ID})
	if err != nil {
		return 0, err
	}
	rides := counted[activity.ID]
	if len(rides) == 0 {
		return 0, nil
	}
	src, err := LoadEffectiveDetailSources(ctx, db.Pool, activity.ID)
	if err != nil {
		return 0, err
	}
	if src.MovingTimeSource == valuecheck.SourceRecording {
		seconds, derived, err := derivedMovingTime(ctx, db.Pool, src, rides)
		if err != nil || derived {
			return int(seconds), err
		}
	}

	points, err := loadRidePoints(ctx, db.Pool, activity.ID, rides)
	if err != nil {
		return 0, err
	}
	timer := src.MovingTimeOrigin == model.OriginDeviceSession ||
		activity.TimerTimeS != nil && activity.MovingTimeS != nil && *activity.TimerTimeS == *activity.MovingTimeS
	if timer {
		var end time.Time
		if src.EndedAt != nil {
			end = *src.EndedAt
		}
		paused, err := loadValueCheckPauses(ctx, db.Pool, activity.ID, end)
		if err != nil {
			return 0, err
		}
		return int(timerDuring(rides, points, paused, activity).Seconds()), nil
	}

	subType := strOrEmpty(activity.SubType)
	seconds, next := 0, 0
	for _, ride := range rides {
		for next < len(points) && points[next].Time.Before(ride.Start) {
			next++
		}
		from := next
		for next < len(points) && !points[next].Time.After(ride.End) {
			next++
		}
		if inside := points[from:next]; src.MovingTimeOrigin == model.OriginStreamMin {
			seconds += activityutil.CalcMovingTimeForTuple(inside, activity.SportType, subType)
		} else {
			seconds += activityutil.WindowMovingTime(inside, activity.SportType, subType, int(ride.End.Sub(ride.Start).Seconds()), nil)
		}
	}
	return seconds, nil
}

// derivedMovingTime is the part of a moving time derived from the recording
// that the rides take. ok is false when the recording gives none.
func derivedMovingTime(ctx context.Context, q Querier, src EffectiveDetailSources, rides []bestefforts.TimeRange) (seconds float64, ok bool, err error) {
	src.ElevationSource = valuecheck.SourceFile
	type values struct{ moving, distance, average, maximum *float64 }
	parts := make([]values, len(rides))
	rows := make([]detailRow, len(rides))
	for i := range rides {
		p := &parts[i]
		rows[i] = detailRow{
			start: &rides[i].Start, end: &rides[i].End,
			movingS: &p.moving, distanceM: &p.distance, avgSpeedMS: &p.average, maxSpeedMS: &p.maximum,
		}
	}
	set, _, err := adjustDetailRows(ctx, q, src, rows)
	if err != nil || set&detailFieldMovingTime == 0 {
		return 0, false, err
	}
	for _, p := range parts {
		if p.moving != nil {
			seconds += *p.moving
		}
	}
	return seconds, true, nil
}

// timerDuring is how long the device timer ran during the rides: their duration
// without the pauses. A file without timer events shows a pause as a gap. Both
// together cannot exceed what the timer left out of the whole recording.
func timerDuring(rides []bestefforts.TimeRange, points []model.StreamPoint, paused []valuecheck.TimeRange, activity *model.Activity) time.Duration {
	if len(paused) == 0 {
		for i := 1; i < len(points); i++ {
			if from, to := points[i-1].Time, points[i].Time; to.Sub(from) > sessionGradeMaxGap {
				paused = append(paused, valuecheck.TimeRange{Start: from, End: to})
			}
		}
	}
	var riding, pausing time.Duration
	for _, ride := range rides {
		riding += ride.End.Sub(ride.Start)
		for _, p := range paused {
			from, to := p.Start, p.End
			if from.Before(ride.Start) {
				from = ride.Start
			}
			if to.After(ride.End) {
				to = ride.End
			}
			pausing += max(0, to.Sub(from))
		}
	}
	if activity.ElapsedTimeS != nil && activity.MovingTimeS != nil {
		pausing = min(pausing, time.Duration(max(0, *activity.ElapsedTimeS-*activity.MovingTimeS))*time.Second)
	}
	return riding - pausing
}

// loadRidePoints reads the recording from the start of the first ride to the
// end of the last one.
func loadRidePoints(ctx context.Context, q Querier, activityID string, rides []bestefforts.TimeRange) ([]model.StreamPoint, error) {
	first, last := rides[0].Start, rides[0].End
	for _, ride := range rides {
		if ride.End.After(last) {
			last = ride.End
		}
	}
	var points []model.StreamPoint
	err := loadActivityStreamRows(ctx, q, activityID,
		`SELECT time, speed_ms, lat, lng FROM activity_streams WHERE activity_id = $1 AND time BETWEEN $2 AND $3`,
		` ORDER BY time`, []any{first, last}, nil, func() { points = nil },
		func(rows pgx.Rows) error {
			var p model.StreamPoint
			if err := rows.Scan(&p.Time, &p.SpeedMS, &p.Lat, &p.Lng); err != nil {
				return err
			}
			points = append(points, p)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get moving time of the lifts: %w", err)
	}
	return points, nil
}
