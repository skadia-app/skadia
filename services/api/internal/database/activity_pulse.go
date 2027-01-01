package database

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// maxPulsePoints is the most values of a pulse curve.
	maxPulsePoints = 400
	// pulseGapS separates two stretches of a curve.
	pulseGapS = 60
	// minPulseS is the shortest time between the first and the last value.
	minPulseS = 120
)

var measurementPulseLoad = measurementLoad(`SELECT time, heart_rate`)

// activityPulse returns the heart rate of an activity over the time since start
// from its recordings, for a picture.
func (db *DB) activityPulse(ctx context.Context, userID string, start time.Time, legs []string) ([][]model.PulsePoint, error) {
	var points []model.PulsePoint
	for _, leg := range legs {
		err := db.withOwnedActivityMeasurementTx(ctx, userID, leg, "self", func(tx pgx.Tx, rootID string) error {
			src, err := loadEffectiveStreamSource(ctx, tx, rootID)
			if err != nil {
				return err
			}
			before := len(points)
			_, err = queryEffectiveRows(ctx, tx, measurementPulseLoad, src, func() { points = points[:before] }, func(rows pgx.Rows) error {
				var at time.Time
				var rate *int16
				if err := rows.Scan(&at, &rate); err != nil {
					return fmt.Errorf("scan activity pulse: %w", err)
				}
				if rate != nil && *rate > 0 {
					points = append(points, model.PulsePoint{Second: int(at.Sub(start).Seconds()), HeartRate: int(*rate)})
				}
				return nil
			})
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("load the pulse of the latest activity: %w", err)
		}
	}
	slices.SortStableFunc(points, func(a, b model.PulsePoint) int { return cmp.Compare(a.Second, b.Second) })
	return pulseCurve(points, maxPulsePoints), nil
}

// pulseCurve splits the values, which are in the order of time, where there are
// none for more than a minute, and keeps at most the given number of them. Nil
// if they cover less than two minutes.
func pulseCurve(points []model.PulsePoint, most int) [][]model.PulsePoint {
	if len(points) == 0 || points[len(points)-1].Second-points[0].Second < minPulseS {
		return nil
	}
	var lines [][]model.PulsePoint
	from := 0
	for i := 1; i <= len(points); i++ {
		if i == len(points) || points[i].Second-points[i-1].Second > pulseGapS {
			lines = append(lines, points[from:i:i])
			from = i
		}
	}
	if len(points) <= most {
		return lines
	}
	return thinPulse(lines, most)
}

func pulseSeconds(line []model.PulsePoint) int { return line[len(line)-1].Second - line[0].Second }

// thinPulse keeps the ends of each line, the highest value and others evenly
// spread over the time. Where the ends alone are too many, the shortest lines go.
func thinPulse(lines [][]model.PulsePoint, most int) [][]model.PulsePoint {
	top := model.PulsePoint{}
	for _, p := range slices.Concat(lines...) {
		if p.HeartRate > top.HeartRate {
			top = p
		}
	}
	hasTop := func(line []model.PulsePoint) bool { return slices.Contains(line, top) }
	if kept := (most - 1) / 2; len(lines) > kept {
		lines = slices.Clone(lines)
		slices.SortStableFunc(lines, func(a, b []model.PulsePoint) int {
			if hasTop(a) != hasTop(b) {
				return map[bool]int{true: -1, false: 1}[hasTop(a)]
			}
			return cmp.Compare(pulseSeconds(b), pulseSeconds(a))
		})
		lines = lines[:kept]
		slices.SortFunc(lines, func(a, b []model.PulsePoint) int { return cmp.Compare(a[0].Second, b[0].Second) })
	}

	total := 0
	for _, line := range lines {
		total += pulseSeconds(line)
	}
	inner := most - 2*len(lines) - 1
	thinned := make([][]model.PulsePoint, len(lines))
	for i, line := range lines {
		first, length, last := line[0].Second, pulseSeconds(line), len(line)-1
		steps, step := 0, 0
		if total > 0 {
			steps = inner * length / total
		}
		for j, p := range line {
			// The first value in each of the equal parts of the time.
			inStep := step < steps && p.Second-first >= (step+1)*length/(steps+1)
			for step < steps && p.Second-first >= (step+1)*length/(steps+1) {
				step++
			}
			if j == 0 || j == last || inStep || p == top {
				thinned[i] = append(thinned[i], p)
			}
		}
	}
	return thinned
}
