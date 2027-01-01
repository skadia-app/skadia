package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// maxTourPoints is the most points GetLatestTour returns for all lines together.
// A recording often has more than 15,000.
const maxTourPoints = 800

// GetLatestTour returns the newest activity of the activity list that has a
// track covered outside, or nil. A recording group stands for its primary
// recording. Whether the activity counts in statistics does not matter.
func (db *DB) GetLatestTour(ctx context.Context, userID string) (*model.LatestTour, error) {
	// The track is read after the search. If the activity is deleted in between,
	// the second search finds the one before it.
	for range 2 {
		tour, legs, err := db.findLatestTour(ctx, userID)
		if tour == nil || err != nil {
			return nil, err
		}
		lines, err := db.tourLines(ctx, userID, legs)
		if err != nil {
			return nil, err
		}
		if len(lines) == 0 {
			continue
		}
		for _, line := range lines {
			for _, p := range line {
				if p.ElevationM != nil && (tour.MaxElevationM == nil || *p.ElevationM > *tour.MaxElevationM) {
					tour.MaxElevationM = p.ElevationM
				}
			}
		}
		tour.Lines = thinTour(lines, maxTourPoints)
		return tour, nil
	}
	return nil, nil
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

// findLatestTour returns the activity and the recordings with its track. Having
// GPS is not enough: some activities are marked so without a stored track.
func (db *DB) findLatestTour(ctx context.Context, userID string) (*model.LatestTour, []string, error) {
	var tour *model.LatestTour
	var legs []string
	err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		var filter OutingFilter
		found := &model.LatestTour{}
		dest := append(activitySummaryDest(&found.ActivitySummary), withoutLiftsDest(&found.WithoutLifts)...)
		err := tx.QueryRow(ctx, `
			SELECT `+activitySummarySQL("a")+`, `+withoutLiftsSQL+`, latest.legs
			FROM (
				SELECT a.id, parts.legs
				FROM activities a
				CROSS JOIN LATERAL (
					SELECT array_agg(source.id::text ORDER BY r.source_started_at, r.source_id) AS legs
					FROM `+trackPartsSQL(outdoorTrackSQL+` AND ST_NPoints(t.track_full) > 1`)+`
				) parts
				WHERE `+filter.ListedSQL()+` AND parts.legs IS NOT NULL
				ORDER BY a.started_at DESC, a.id DESC
				LIMIT 1
			) latest
			JOIN activities a ON a.id = latest.id `+ActivityNetJoinSQL(),
			filter.QueryArgs(accountID)...).Scan(append(dest, &legs)...)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("find the latest tour: %w", err)
		}
		tour = found
		return nil
	})
	return tour, legs, err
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
