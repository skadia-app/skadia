package database

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CheckpointRecording holds one recording only. The same immutable input can
// be measured against several courses, including the opposite direction.
type CheckpointRecording struct {
	points []checkpointFix
}

// CheckpointPosition identifies the first stored row at this instant in the
// inclusive window, counting invalid and duplicate rows too (zero based).
type CheckpointPosition struct {
	Index    int
	Time     time.Time
	Lat, Lng float64
}

const checkpointMaxEdgeM = 2000.0

type checkpointFix struct {
	CheckpointPosition
	altitude *float64
	meters   float64 // from the preceding fix
	gap      bool    // no incoming edge
	restart  bool    // stop and restart at this fix, both adjacent edges may exist
}

// LoadCheckpointRecordingTx requires the owner's account transaction and a
// consistent snapshot (or the writer's locks). A missing or foreign activity
// is an error, a valid window without usable rows is an empty recording.
func LoadCheckpointRecordingTx(ctx context.Context, tx pgx.Tx, userID, activityID string) (CheckpointRecording, error) {
	window, known, events, err := loadRecordingWindowTx(ctx, tx, userID, activityID, true)
	if err != nil {
		return CheckpointRecording{}, fmt.Errorf("checkpoint activity: %w", err)
	}
	w, _, err := ActivityEditWindow(ctx, tx, activityID, userID)
	if err != nil {
		return CheckpointRecording{}, err
	}
	src := checkpointStreamWindow(activityID, window, known, w)
	if src.WindowDegenerate() {
		return CheckpointRecording{}, nil
	}
	// Only the windowed query. Never retry an empty result unwindowed.
	rows, err := queryEffectiveWindow(ctx, tx, "SELECT time, lat, lng, altitude_m"+effectiveWindowSQL, src)
	if err != nil {
		return CheckpointRecording{}, fmt.Errorf("checkpoint positions: %w", err)
	}
	defer rows.Close()
	var reader checkpointReader
	reader.timer, reader.stopped = window.TimerHistory(events)
	for rows.Next() {
		if err := reader.scan(rows); err != nil {
			return CheckpointRecording{}, fmt.Errorf("checkpoint fix: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return CheckpointRecording{}, fmt.Errorf("checkpoint positions: %w", err)
	}
	return reader.finish(), nil
}

// Keep checkpoint row indices identical for single and batched reads, even
// when a trim carries more precision than a stored timestamp.
func checkpointStreamWindow(activityID string, window activitytime.Window, known bool, w editor.Window) model.EffectiveStreamSources {
	src := model.EffectiveStreamSources{ActivityID: activityID, StartedAt: window.Start}
	if known {
		src.EndedAt = &window.End
	}
	if w.From != nil && w.From.After(src.StartedAt) {
		// A sub-microsecond lower cut must never include the row just before it.
		src.StartedAt = w.From.Add(time.Microsecond - time.Nanosecond).Truncate(time.Microsecond)
	}
	if w.To != nil && (src.EndedAt == nil || w.To.Before(*src.EndedAt)) {
		src.EndedAt = new(w.To.Truncate(time.Microsecond))
	}
	return src
}

// checkpointReader consumes rows in stored time order. Delay accepting a
// position until every row with the same timestamp has been seen.
type checkpointReader struct {
	recording CheckpointRecording
	rows      int
	pending   checkpointFix
	invalid   bool
	gap       bool
	timer     []model.EventRecord
	stopped   bool
}

// A map read also returns visibility of the incoming edge. Always consume
// the original position, including hidden rows, to preserve indices and gaps.
func (r *checkpointReader) scan(row pgx.Row, extra ...any) error {
	var at time.Time
	var lat, lng, altitude *float64
	if err := row.Scan(append([]any{&at, &lat, &lng, &altitude}, extra...)...); err != nil {
		return err
	}
	r.add(at.UTC(), lat, lng, altitude)
	return nil
}

func (r *checkpointReader) add(at time.Time, lat, lng, altitude *float64) {
	valid := lat != nil && lng != nil && activityutil.IsValidGPSCoord(*lat, *lng)
	if altitude != nil && !checkpointFinite(*altitude) {
		altitude = nil
	}
	if r.rows == 0 || !at.Equal(r.pending.Time) {
		r.flush()
		r.pending = checkpointFix{Index: r.rows, Time: at, altitude: altitude}
		r.invalid = !valid
		if valid {
			r.pending.Lat, r.pending.Lng = *lat, *lng
		}
	} else {
		if !valid || r.pending.Lat != *lat || r.pending.Lng != *lng {
			r.invalid = true
		}
		if altitude == nil || r.pending.altitude == nil || *altitude != *r.pending.altitude {
			r.pending.altitude = nil
		}
	}
	r.rows++
}

func (r *checkpointReader) finish() CheckpointRecording {
	r.flush()
	return r.recording
}

func (r *checkpointReader) flush() {
	if r.rows == 0 {
		return
	}
	if r.invalid {
		r.gap = true
		return
	}
	p := r.pending
	p.gap = r.gap || len(r.recording.points) == 0
	r.gap = false
	r.applyTimer(&p)
	if !p.gap {
		prev := r.recording.points[len(r.recording.points)-1]
		p.meters = checkpointDistanceM(prev.Lat, prev.Lng, p.Lat, p.Lng)
		p.gap = p.Time.Sub(prev.Time) > 300*time.Second || math.Abs(prev.Lng-p.Lng) > 180 ||
			!checkpointFinite(p.meters) || p.meters > checkpointMaxEdgeM+checkpointMeterEpsilon
	}
	r.recording.points = append(r.recording.points, p)
}

// A stop can end an edge and a restart can begin one. Even a zero-length
// pause splits a visit and forbids interpolation across the transition.
func (r *checkpointReader) applyTimer(p *checkpointFix) {
	p.gap = p.gap || r.stopped
	for len(r.timer) > 0 && !r.timer[0].Timestamp.After(p.Time) {
		e := r.timer[0]
		r.timer = r.timer[1:]
		r.stopped = e.EventType != valueCheckEventTypeStart
		if r.stopped {
			if e.Timestamp.Before(p.Time) {
				p.gap = true
			} else {
				p.restart = true
			}
		}
	}
	p.restart = p.restart && !r.stopped
}
