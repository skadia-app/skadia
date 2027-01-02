package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// maxTourPoints is the most points GetLatestActivity returns for all lines together.
// A recording often has more than 15,000.
const maxTourPoints = 800

// recentTourDays is how many days, today included, a tour outside is shown
// although something without a track came after it.
const recentTourDays = 7

// GetLatestActivity returns what the dashboard shows at the top, a tour or an
// activity without a track, or neither for an account without activities.
//
// The newest tour covered outside in the last days comes first, else the newest
// listed activity. A recording group stands for its primary recording. Whether
// the activity counts in statistics does not matter.
func (db *DB) GetLatestActivity(ctx context.Context, userID string) (*model.LatestTour, *model.LatestActivity, error) {
	// The recording is read after the search. If the activity is deleted in
	// between, the second search finds the one before it.
	for range 2 {
		found, err := db.findLatestActivity(ctx, userID, time.Now())
		if found == nil || err != nil {
			return nil, nil, err
		}
		if len(found.trackLegs) > 0 {
			lines, err := db.tourLines(ctx, userID, found.trackLegs)
			if err != nil {
				return nil, nil, err
			}
			if len(lines) > 0 {
				return &model.LatestTour{
					ActivitySummary: found.ActivitySummary, WithoutLifts: found.WithoutLifts, Lines: thinTour(lines, maxTourPoints),
				}, nil, nil
			}
			continue
		}
		found.Pulse, err = db.activityPulse(ctx, userID, found.StartedAt, found.legs)
		if errors.Is(err, ErrActivityNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		return nil, &found.LatestActivity, nil
	}
	return nil, nil, nil
}

// tourLines returns the tracks of the recordings, without deleted ones. The
// distance goes on from one to the next.
func (db *DB) tourLines(ctx context.Context, userID string, legs []string) ([][]model.TourPoint, error) {
	var lines [][]model.TourPoint
	from := 0.0
	for _, leg := range legs {
		line, err := db.tourLine(ctx, userID, leg, from)
		if errors.Is(err, ErrActivityNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(line) > 1 {
			lines = append(lines, line)
			from = line[len(line)-1].DistanceM
		}
	}
	return lines, nil
}

// latestActivity has the recordings of the activity, and those of them with a
// track covered outside.
type latestActivity struct {
	model.LatestActivity
	legs, trackLegs []string
}

// findLatestActivity chooses what GetLatestActivity returns, or nil. Having GPS
// is not enough for a tour: some activities are marked so without a stored track.
func (db *DB) findLatestActivity(ctx context.Context, userID string, now time.Time) (*latestActivity, error) {
	var latest *latestActivity
	err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		profile, err := readRequestAccountProfile(ctx, tx)
		if err != nil {
			return err
		}
		first := CalendarDay(now.In(profile.Location)).AddDate(0, 0, 1-recentTourDays)
		// The instants on both sides of the day only keep the search short.
		latest, err = queryLatestActivity(ctx, tx, accountID, now, func(filter *OutingFilter) string {
			zone := cal.zoneSQL(filter.Arg)
			return ` AND parts.track_legs IS NOT NULL AND a.started_at > ` + filter.Arg(first.AddDate(0, 0, -2)) + `
				AND ` + localDateSQL("a.started_at", zone("a.timezone")) + ` >= ` + filter.Arg(first.Format(time.DateOnly)) + `::date`
		})
		if latest != nil || err != nil {
			return err
		}
		latest, err = queryLatestActivity(ctx, tx, accountID, now, func(*OutingFilter) string { return "" })
		return err
	})
	return latest, err
}

// queryLatestActivity returns the newest listed activity that meets the
// condition. One that begins more than a day from now has a wrong time.
func queryLatestActivity(ctx context.Context, tx pgx.Tx, accountID string, now time.Time, condition func(*OutingFilter) string) (*latestActivity, error) {
	var filter OutingFilter
	where := ` AND a.started_at <= ` + filter.Arg(now.AddDate(0, 0, 1)) + condition(&filter)
	found := &latestActivity{}
	dest := append(activitySummaryDest(&found.ActivitySummary), withoutLiftsDest(&found.WithoutLifts)...)
	err := tx.QueryRow(ctx, `
		SELECT `+activitySummarySQL("a")+`, `+withoutLiftsSQL+`, a.max_heart_rate, latest.track_legs,
		       (SELECT array_agg(r.source_id::text ORDER BY r.source_started_at, r.source_id)
		        FROM public.skadia_activity_recording_sources r WHERE r.root_id = a.id AND r.user_id = a.user_id)
		FROM (
			SELECT a.id, parts.track_legs
			FROM activities a
			CROSS JOIN LATERAL (
				SELECT array_agg(source.id::text ORDER BY r.source_started_at, r.source_id) AS track_legs
				FROM `+trackPartsSQL(outdoorTrackSQL+` AND ST_NPoints(t.track_full) > 1`)+`
			) parts
			WHERE `+filter.ListedSQL()+where+`
			ORDER BY a.started_at DESC, a.id DESC
			LIMIT 1
		) latest
		JOIN activities a ON a.id = latest.id `+ActivityNetJoinSQL(),
		filter.QueryArgs(accountID)...).Scan(append(dest, &found.MaxHeartRate, &found.trackLegs, &found.legs)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find the latest activity: %w", err)
	}
	return found, nil
}

// tourLine returns the track of one recording. Its distance starts at from.
func (db *DB) tourLine(ctx context.Context, userID, activityID string, from float64) ([]model.TourPoint, error) {
	rows, err := db.GetEffectiveCourseStream(ctx, userID, activityID)
	if err != nil {
		return nil, fmt.Errorf("load the course of the latest tour: %w", err)
	}
	if line := tourLineOfRows(rows, from); len(line) > 1 {
		return line, nil
	}
	// Only the stored track is left, without elevations and distances.
	track, err := db.GetOwnedActivityTrack(ctx, userID, activityID)
	if err != nil {
		return nil, fmt.Errorf("load the track of the latest tour: %w", err)
	}
	if track == nil {
		return nil, ErrActivityNotFound
	}
	var positions [][]float64
	if err := json.Unmarshal(track.Coordinates, &positions); err != nil {
		return nil, fmt.Errorf("read the track of the latest tour: %w", err)
	}
	rows = rows[:0]
	for _, p := range positions {
		if len(p) >= 2 {
			rows = append(rows, model.StreamPoint{Lng: &p[0], Lat: &p[1]})
		}
	}
	return tourLineOfRows(rows, from), nil
}

// tourLineOfRows keeps the rows with a position. Until the first recorded distance
// and where one is missing it follows the track. The distance never goes back.
func tourLineOfRows(rows []model.StreamPoint, from float64) []model.TourPoint {
	line := make([]model.TourPoint, 0, len(rows))
	reached := from
	var offset *float64 // from the recorded distances, which can start anywhere
	for i := range rows {
		row := &rows[i]
		located := row.Lat != nil && row.Lng != nil
		if located && len(line) > 0 && (row.DistanceM == nil || offset == nil) {
			before := line[len(line)-1]
			reached = max(reached, before.DistanceM+geo.DistanceHaversine(before.Lat, before.Lng, *row.Lat, *row.Lng))
		}
		if row.DistanceM != nil {
			if offset == nil {
				offset = new(reached - *row.DistanceM)
			}
			reached = max(reached, *row.DistanceM+*offset)
		}
		if located {
			line = append(line, model.TourPoint{Lat: *row.Lat, Lng: *row.Lng, DistanceM: reached, ElevationM: row.AltitudeM})
		}
	}
	return line
}

// thinTour keeps about most points, evenly spread over the way, and always the
// ends of each line and the highest and the lowest point of all. Where it can
// choose, it takes a point with an elevation.
func thinTour(lines [][]model.TourPoint, most int) [][]model.TourPoint {
	total, count := 0.0, 0
	ways := make([][]float64, len(lines))
	for i, line := range lines {
		ways[i] = wayAlong(line)
		total += ways[i][len(line)-1]
		count += len(line)
	}
	if count <= most {
		return lines
	}
	keep := extremePoints(lines)
	inner := max(most-2*len(lines)-2, 0)
	thinned := make([][]model.TourPoint, len(lines))
	for i, line := range lines {
		last := len(line) - 1
		keep[i] = append(keep[i], 0, last)
		if length := ways[i][last]; total > 0 {
			steps := int(float64(inner) * length / total)
			at := 0
			for step := range steps {
				from, to := length*float64(step)/float64(steps), length*float64(step+1)/float64(steps)
				at = nearestPoint(line, ways[i], at, from, to, func(j int) { keep[i] = append(keep[i], j) })
			}
		}
		slices.Sort(keep[i])
		for _, j := range slices.Compact(keep[i]) {
			thinned[i] = append(thinned[i], line[j])
		}
	}
	return thinned
}

// wayAlong returns how far each point is from the first. Where the recorded
// distance stands still although the position moves, for example because a sensor
// failed, it follows the positions.
func wayAlong(line []model.TourPoint) []float64 {
	way := make([]float64, len(line))
	for i := 1; i < len(line); i++ {
		before, p := line[i-1], line[i]
		step := p.DistanceM - before.DistanceM
		if step == 0 {
			step = geo.DistanceHaversine(before.Lat, before.Lng, p.Lat, p.Lng)
		}
		way[i] = way[i-1] + step
	}
	return way
}

// extremePoints returns for each line the index of the highest and of the lowest
// point of all lines, if it is on this one.
func extremePoints(lines [][]model.TourPoint) [][]int {
	found := make([][]int, len(lines))
	for _, sign := range []float64{1, -1} {
		best, onLine, at := math.Inf(-1), -1, 0
		for i, line := range lines {
			for j, p := range line {
				if p.ElevationM != nil && *p.ElevationM*sign > best {
					best, onLine, at = *p.ElevationM*sign, i, j
				}
			}
		}
		if onLine >= 0 {
			found[onLine] = append(found[onLine], at)
		}
	}
	return found
}

// nearestPoint passes the point closest to the middle of a stretch to found, if
// there is one, and returns the first point behind it. It starts looking at at.
func nearestPoint(line []model.TourPoint, way []float64, at int, from, to float64, found func(int)) int {
	middle, best, bestOff := (from+to)/2, -1, math.Inf(1)
	for ; at < len(line) && way[at] < to; at++ {
		off := math.Abs(way[at] - middle)
		if line[at].ElevationM == nil {
			off += to - from // farther than any with an elevation
		}
		if off < bestOff {
			best, bestOff = at, off
		}
	}
	if best >= 0 {
		found(best)
	}
	return at
}
