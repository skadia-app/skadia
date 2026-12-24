package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RebuildEditedActivityTrackTx replaces the track and its privacy mask in the
// transaction that edited the streams. The caller holds the stream lock and
// supplies the complete stream before and after the edit, in time order.
func (db *DB) RebuildEditedActivityTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string, before, after []editor.StreamPoint) error {
	w, err := beginTrackWriteTx(ctx, tx, activityID)
	if err != nil {
		return err
	}
	if w.retired {
		// An effort that ends in the last shown second is among them. The
		// matcher may have run already, so it runs again.
		if err := enqueueDerivedRecomputeTx(ctx, tx, activityID, userID, false); err != nil {
			return err
		}
	}
	line, err := highRateTrackTx(ctx, tx, activityID, userID)
	if err != nil {
		return err
	}
	if line != nil {
		// An older track can still show the whole recording.
		stored, err := w.storeHighRateTx(ctx, tx, line, after, positionsInside(before, w.window), before)
		if err != nil {
			return err
		}
		if stored {
			return syncTrackColumns(ctx, tx, activityID, userID)
		}
	}
	return w.rebuildWithColumnsTx(ctx, tx, userID)
}

// syncTrackColumns sets has_gps and the location markers of the activity from
// its track, even when the first or last fix was removed. The public track may
// be masked.
func syncTrackColumns(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE activities a
		SET has_gps = true, start_location = ST_StartPoint(t.track_full), end_location = ST_EndPoint(t.track_full)
		FROM activity_tracks t
		WHERE a.id = $1 AND a.user_id = $2 AND t.activity_id = a.id`, activityID, userID); err != nil {
		return fmt.Errorf("update activity from track: %w", err)
	}
	return nil
}

// spliceHighRateTrack keeps bursts whose two bounding seconds are unchanged.
// Import emits a burst only between consecutive, valid stream anchors. The
// geometry has no timestamps, so match those anchors as an ordered subsequence.
// Return nil for a 1 Hz rebuild if the alignment is unsafe or no bursts remain.
func spliceHighRateTrack(line orb.LineString, before, after []editor.StreamPoint) []model.TrackPoint {
	if len(line) < 2 || len(before) != len(after) {
		return nil
	}
	indices := matchTrackAnchors(line, before, after)
	if indices == nil {
		return nil
	}

	// A repeated coordinate can also be a burst sample. Compare the earliest
	// and latest possible matches at each cut so we never keep a stale sample
	// from an edited interval. Ties inside untouched stretches are harmless.
	unchanged := func(i int) bool {
		return i >= 0 && i < len(indices) && indices[i] >= 0 && validAnchor(after[i]) &&
			line[indices[i]] == (orb.Point{*after[i].Lng, *after[i].Lat})
	}
	last := len(line) - 1
	for i, j := range slices.Backward(indices) {

		if j < 0 {
			continue
		}
		if j == 0 {
			break // the first valid anchor is always the first vertex
		}
		for last > j && line[last] != line[j] {
			last--
		}
		if last != j && unchanged(i) && unchanged(i-1) != unchanged(i+1) {
			return nil
		}
		last--
	}

	out := make([]model.TrackPoint, 0, len(line))
	hasBurst := false
	for i, p := range after {
		if !validAnchor(p) {
			continue
		}
		if unchanged(i-1) && unchanged(i) {
			for _, v := range line[indices[i-1]+1 : indices[i]] {
				out = append(out, model.TrackPoint{Lat: v[1], Lng: v[0]})
				hasBurst = true
			}
		}
		out = append(out, model.TrackPoint{Lat: *p.Lat, Lng: *p.Lng})
	}
	if !hasBurst {
		return nil
	}
	return out
}

// matchTrackAnchors returns the earliest matching vertex per stream row
// (-1 for a missing position). Consecutive anchors can have intervening
// vertices only when their original timestamps are one second apart.
func matchTrackAnchors(line orb.LineString, before, after []editor.StreamPoint) []int {
	// The first and last valid anchors are always line endpoints, even
	// when a burst sample repeats the same coordinate.
	end := len(before) - 1
	for end >= 0 && !validAnchor(before[end]) {
		end--
	}
	indices := make([]int, len(before))
	next := 0
	for i, p := range before {
		if !p.Time.Equal(after[i].Time) || (i > 0 && !p.Time.After(before[i-1].Time)) {
			return nil
		}
		indices[i] = -1
		if !validAnchor(p) {
			continue
		}
		point := orb.Point{*p.Lng, *p.Lat}
		start := next
		if i == end && next < len(line) {
			next = len(line) - 1
		}
		for next < len(line) && line[next] != point {
			next++
		}
		if next == len(line) {
			return nil
		}
		if next > start && (i == 0 || indices[i-1] < 0 || p.Time.Unix() != before[i-1].Time.Unix()+1) {
			return nil // unexpected leading vertices or a burst across a gap
		}
		indices[i] = next
		next++
	}
	if next != len(line) {
		return nil
	}

	return indices
}

func validAnchor(p editor.StreamPoint) bool {
	return p.Lat != nil && p.Lng != nil && activityutil.IsValidGPSCoord(*p.Lat, *p.Lng)
}
