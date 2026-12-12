package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RebuildEditedActivityTrackTx replaces the track and its privacy mask in the
// transaction that edited the streams. The caller holds the stream lock and
// supplies the complete stream before and after the edit, in time order.
func (db *DB) RebuildEditedActivityTrackTx(ctx context.Context, tx pgx.Tx, activityID, userID string, before, after []editor.StreamPoint) error {
	// WKB retains the exact doubles shared by the stream and the imported
	// geometry. The rounded coordinates of the map response cannot do this.
	var wkb []byte
	if err := tx.QueryRow(ctx, `
		SELECT CASE WHEN t.is_high_rate THEN ST_AsBinary(t.track_full) END
		FROM activities a LEFT JOIN activity_tracks t ON t.activity_id = a.id
		WHERE a.id = $1 AND a.user_id = $2`, activityID, userID).Scan(&wkb); err != nil {
		return fmt.Errorf("load track for GPS edit: %w", err)
	}
	if len(wkb) > 0 {
		geom, err := geo.UnmarshalWKB(wkb)
		if err != nil {
			return fmt.Errorf("decode track for GPS edit: %w", err)
		}
		line, _ := geom.(orb.LineString)
		if track := spliceHighRateTrack(line, before, after); track != nil {
			if err := insertTrack(ctx, tx, activityID, track, true); err != nil {
				return err
			}
			if err := syncTrackPublicIfNeededOn(ctx, tx, activityID, userID); err != nil {
				return err
			}
			return syncEditedEndpoints(ctx, tx, activityID, userID)
		}
	}
	hasTrack, err := rebuildActivityTrackTx(ctx, tx, activityID, userID)
	if err != nil || !hasTrack {
		return err
	}
	return syncEditedEndpoints(ctx, tx, activityID, userID)
}

// Use the same geometry for the location markers and the edited track, even
// when the first or last fix was removed. The public track may be masked.
func syncEditedEndpoints(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	_, err := tx.Exec(ctx, `
		UPDATE activities a
		SET start_location = ST_StartPoint(t.track_full), end_location = ST_EndPoint(t.track_full)
		FROM activity_tracks t
		WHERE a.id = $1 AND a.user_id = $2 AND t.activity_id = a.id`, activityID, userID)
	return err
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
	for i := len(indices) - 1; i >= 0; i-- {
		j := indices[i]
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
