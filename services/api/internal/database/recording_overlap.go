package database

import (
	"context"
	"time"
)

// FindOverlappingRecording returns the activity that most likely shows what was
// recorded from start to end, empty if there is none. Its time and that of the
// recording have more than half of the shorter one in common, and no other
// activity has more.
//
// A trimmed or split activity counts with its whole recording, and a multisport
// recording from its first leg to its last. The activities of a group that the
// user made count on their own, as do those entered by hand. The result of a
// fusion does not count, its sources do.
func (db *DB) FindOverlappingRecording(ctx context.Context, userID string, start, end time.Time) (string, error) {
	list, err := readRecordings(ctx, db.Pool, true, `a.user_id = $1 AND NOT `+MergedActivitySQL("a")+`
		AND NOT (a.sport_type = 'multisport' AND a.file_hash IS NULL AND EXISTS (SELECT 1 FROM activities leg WHERE leg.parent_id = a.id AND leg.user_id = a.user_id))
		AND COALESCE(a.parent_id, a.id) IN (
			SELECT COALESCE(c.parent_id, c.id) FROM activities c
			WHERE c.user_id = $1 AND (c.started_at < $3 AND `+knownEndSQL("c")+` > $2
				OR `+WindowEditedSQL("c.id")+` AND (c.stream_time_rev IS DISTINCT FROM c.streams_rev OR c.stream_time_min < $3 AND c.stream_time_max > $2))
			UNION ALL SELECT leg.parent_id FROM activities leg WHERE leg.user_id = $1 AND leg.parent_id IS NOT NULL
			GROUP BY leg.parent_id HAVING min(leg.started_at) < $3 AND max(`+knownEndSQL("leg")+`) > $2)
		ORDER BY a.id`, userID, start, end)
	if err != nil {
		return "", err
	}
	type period struct{ start, end time.Time }
	recordings, order := map[string]period{}, []string(nil)
	for _, r := range list {
		if r.Start.IsZero() {
			continue
		}
		p, known := recordings[r.whole]
		if !known {
			p, order = period{r.Start, r.End}, append(order, r.whole)
		}
		if r.Start.Before(p.start) {
			p.start = r.Start
		}
		if r.End.After(p.end) {
			p.end = r.End
		}
		recordings[r.whole] = p
	}
	var id string
	var most time.Duration
	for _, whole := range order {
		p := recordings[whole]
		common := min(p.end.Sub(start), end.Sub(p.start), p.end.Sub(p.start), end.Sub(start))
		if shorter := min(p.end.Sub(p.start), end.Sub(start)); common*2 > shorter && common > most {
			id, most = whole, common
		}
	}
	return id, nil
}
