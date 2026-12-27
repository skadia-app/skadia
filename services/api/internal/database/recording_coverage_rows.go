package database

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The ancillary rows are replaced as groups. Device lists, events, climbs
// and automatic splits do not determine whether to keep the original.
func preservesRecordingRows(ctx context.Context, q Querier, id string, d *model.ActivityData, window activitytime.Window) (int, bool, error) {
	var track, laps int
	var starts, ends []time.Time
	var enough bool
	var zones zoneCounts
	err := q.QueryRow(ctx, `SELECT
  COALESCE((SELECT point_count FROM activity_tracks WHERE activity_id=$1 AND track_full IS NOT NULL),0),
  count(*), array_agg(start_time ORDER BY start_time) FILTER (WHERE start_time IS NOT NULL),
  array_agg(end_time ORDER BY end_time) FILTER (WHERE end_time IS NOT NULL),
  (SELECT count(*) FROM activity_lengths WHERE activity_id=$1) <= $2 AND
  (SELECT count(*) FROM activity_sets WHERE activity_id=$1) <= $3 AND
  (SELECT count(*) FROM activity_jumps WHERE activity_id=$1) <= $4 AND
  (SELECT count(*) FROM activity_segment_laps WHERE activity_id=$1) <= $5 AND
  (SELECT count(*) FROM activity_dive_gases WHERE activity_id=$1) <= $6 AND
  ($7 OR NOT EXISTS (SELECT 1 FROM activity_dive_settings WHERE activity_id=$1)) AND
  (SELECT count(*) FROM activity_rr_intervals WHERE activity_id=$1) <= $8 AND
  (SELECT count(*) FROM activity_hr_data WHERE activity_id=$1) <= $9,
  (SELECT jsonb_object_agg(zone_type, counts) FROM (
     SELECT zone_type, ARRAY[
       count(*) FILTER (WHERE lap_id IS NULL AND segment_lap_id IS NULL),
       count(*) FILTER (WHERE lap_id IS NOT NULL),
       count(*) FILTER (WHERE segment_lap_id IS NOT NULL)] AS counts
     FROM activity_time_in_zone WHERE activity_id=$1 AND seconds>0
     GROUP BY zone_type) z)
 FROM activity_laps WHERE activity_id=$1`,
		id, len(d.Lengths), len(d.Sets), len(d.Jumps), len(d.SegmentLaps), len(d.DiveGases), d.DiveSettings != nil,
		len(d.RRIntervals), len(d.HrData)).Scan(&track, &laps, &starts, &ends, &enough, &zones)
	if err != nil {
		return 0, false, fmt.Errorf("read recording details: %w", err)
	}
	if len(zones) > 0 && !zones.preservedBy(d) {
		return track, false, nil
	}
	if !enough || laps <= 1 {
		return track, enough, nil
	}
	return track, preservesLaps(d.Laps, laps, starts, ends, window), nil
}

func preservesLaps(incoming []model.LapRecord, laps int, starts, ends []time.Time, window activitytime.Window) bool {
	if len(incoming) < laps || len(starts)+len(ends) == 0 {
		return false
	}
	var newStarts, newEnds []time.Time
	for i := range incoming {
		l := &incoming[i]
		if !l.StartTime.IsZero() {
			newStarts = append(newStarts, l.StartTime.Truncate(time.Microsecond))
		}
		if !l.EndTime.IsZero() {
			newEnds = append(newEnds, l.EndTime.Truncate(time.Microsecond))
		}
	}
	return matchBoundaries(starts, newStarts, window) && matchBoundaries(ends, newEnds, window)
}

// A device may stamp the final lap when the user saves the recording.
func clampBoundary(t time.Time, w activitytime.Window) time.Time {
	if !w.Start.IsZero() && !w.End.Before(w.Start) {
		if t.After(w.End) {
			return w.End.Truncate(time.Microsecond)
		}
		if t.Before(w.Start) {
			return w.Start.Truncate(time.Microsecond)
		}
	}
	return t
}

// Use each new boundary at most once. An extra lap can divide a stored
// lap, so compare starts and ends independently.
func matchBoundaries(old, next []time.Time, window activitytime.Window) bool {
	for i := range next {
		next[i] = clampBoundary(next[i], window)
	}
	slices.SortFunc(next, time.Time.Compare)
	for _, boundary := range old {
		boundary = clampBoundary(boundary, window)
		for len(next) > 0 && next[0].Before(boundary.Add(-5*time.Second)) {
			next = next[1:]
		}
		if len(next) == 0 || next[0].After(boundary.Add(5*time.Second)) {
			return false
		}
		next = next[1:]
	}
	return true
}

// Counts per zone type in session, lap and segment lap order, as in the
// stored aggregate. The parent kinds cannot stand in for one another.
type zoneCounts map[string][3]int

func (stored zoneCounts) preservedBy(d *model.ActivityData) bool {
	incoming := make(zoneCounts)
	incoming.add(0, d.TimeInZoneData)
	for i := range d.Laps {
		incoming.add(1, d.LapTimeInZones[d.Laps[i].ID])
	}
	for i := range d.SegmentLaps {
		incoming.add(2, d.SegmentLapTimeInZones[d.SegmentLaps[i].ID])
	}
	for kind, counts := range stored {
		for parent, n := range counts {
			if incoming[kind][parent] < n {
				return false
			}
		}
	}
	return true
}

// Only the first occurrence of an index under the same parent is stored,
// even if that first row carries zero seconds.
func (counts zoneCounts) add(parent int, zones []model.TimeInZoneData) {
	type key struct {
		kind  string
		index int
	}
	seen := make(map[key]bool, len(zones))
	for _, z := range zones {
		k := key{z.ZoneType, z.ZoneIndex}
		if !seen[k] && z.Seconds > 0 {
			row := counts[z.ZoneType]
			row[parent]++
			counts[z.ZoneType] = row
		}
		seen[k] = true
	}
}
