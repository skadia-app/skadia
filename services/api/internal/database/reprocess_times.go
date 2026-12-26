package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// RecordingTiming identifies the original used for a trim or split. The
// bytes always belong to the source activity or its recording parent.
type RecordingTiming struct {
	SourceID string
	Identity ReprocessOriginal
	editor.Timing
}

// CheckTx guards against a source replacement between parsing and writing.
func (t *RecordingTiming) CheckTx(ctx context.Context, tx pgx.Tx, userID string) error {
	return t.checkSourceTx(ctx, tx, userID, false)
}

// CheckRestoredSourceTx also allows a still-open first part to supply a
// completed sibling. Its original must belong to this exact import attempt.
func (t *RecordingTiming) CheckRestoredSourceTx(ctx context.Context, tx pgx.Tx, userID string) error {
	return t.checkSourceTx(ctx, tx, userID, true)
}

func (t *RecordingTiming) checkSourceTx(ctx context.Context, tx pgx.Tx, userID string, restore bool) error {
	current, err := lockOriginalTx(ctx, tx, userID, t.SourceID)
	if err != nil {
		return err
	}
	if restore && current != nil && current.ImportPending && current.ReprocessOriginal == t.Identity && current.FileID != "" {
		var match bool
		if err := tx.QueryRow(ctx, `SELECT import_pending_hash IS NOT DISTINCT FROM file_hash AND file_hash IS NOT NULL FROM activities WHERE user_id=$1 AND id=$2`, userID, t.SourceID).Scan(&match); err != nil {
			return err
		}
		if match {
			return nil
		}
	}
	if current == nil || current.ReprocessOriginal != t.Identity || current.ImportPending {
		return errors.New("recording changed before timing update")
	}
	return nil
}

// ReprocessStoredTimes repairs the wall window without replacing any
// streams. The moving time of a part follows its sport; the other file totals
// stay. An activity without its own original can still
// recover device timing from its split source. The caller holds the
// postprocess lock. Revalidate both identities inside the transaction.
func (db *DB) ReprocessStoredTimes(ctx context.Context, userID, id string, expected ReprocessOriginal, source *RecordingTiming) (bool, error) {
	var change TotalsChange
	updated := false
	err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		info, err := LockReprocessInfoTx(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		if info == nil || info.ReprocessOriginal != expected || info.ImportPending || info.FileID != "" || info.ParentFileID != "" {
			return errors.New("recording unavailable for stored replay")
		}
		var start time.Time
		var end *time.Time
		var elapsed, timer *int
		var hasLegs bool
		if err := tx.QueryRow(ctx, `SELECT a.started_at, a.ended_at, a.elapsed_time_s, a.timer_time_s, `+multisportParentSQL+`
			FROM activities a WHERE a.id=$1 AND a.user_id=$2`, id, userID).Scan(&start, &end, &elapsed, &timer, &hasLegs); err != nil {
			return err
		}
		if hasLegs {
			return errors.New("multisport totals come from the legs")
		}
		if end == nil || end.Before(start) || end.Equal(start) && elapsed != nil && *elapsed > 0 {
			limits, _, err := ActivityEditWindow(ctx, tx, id, userID)
			if err != nil {
				return err
			}
			if limits.To != nil && !limits.To.Before(start) {
				end = limits.To
			} else if source == nil {
				// Stored samples alone do not prove when this fileless recording
				// stopped. Keep an ambiguous window unchanged rather than using
				// a detached clock sample or excluding any existing samples.
				if elapsed == nil || *elapsed < 0 {
					return nil
				}
				reported := start.Add(time.Duration(*elapsed) * time.Second)
				var pointsBeyondEnd bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_streams
					WHERE activity_id=$1 AND time>$2)`, id, reported).Scan(&pointsBeyondEnd); err != nil {
					return err
				}
				if pointsBeyondEnd {
					return nil
				}
				end = &reported
			} else {
				if err := tx.QueryRow(ctx, `SELECT max(time) FROM activity_streams WHERE activity_id=$1 AND time>$2`, id, start).Scan(&end); err != nil {
					return err
				}
				if elapsed != nil && *elapsed >= 0 {
					reported := start.Add(time.Duration(*elapsed) * time.Second)
					if end == nil || reported.After(*end) {
						end = &reported
					}
				}
				if end == nil {
					return nil
				}
			}
		}
		span := (activitytime.Window{Start: start, End: *end}).Elapsed()
		if source != nil {
			if err := source.CheckTx(ctx, tx, userID); err != nil {
				return err
			}
			// Older rows end at their last sample, which can lie after the
			// recording stopped.
			if end.After(source.Window.End) && start.Before(source.Window.End) {
				end = &source.Window.End
				span = (activitytime.Window{Start: start, End: *end}).Elapsed()
			}
			if start.Before(source.Window.Start) || end.After(source.Window.End) {
				return errors.New("split outside source recording")
			}
			timer = source.ClipTimer(start, *end)
			if err := ReplaceTimerEventsTx(ctx, tx, id, source.Events, start, *end); err != nil {
				return err
			}
		} else if timer != nil && (*timer < 0 || *timer > span) {
			timer = nil
		}
		tag, err := tx.Exec(ctx, `UPDATE activities SET elapsed_time_s=$3,ended_at=$4,timer_time_s=$5
			WHERE id=$1 AND user_id=$2 AND (elapsed_time_s IS DISTINCT FROM $3
				OR ended_at IS DISTINCT FROM $4 OR timer_time_s IS DISTINCT FROM $5)`, id, userID, span, *end, timer)
		if err != nil {
			return err
		}
		updated = true
		moving, _, err := windowMovingTimeTx(ctx, tx, userID, id, info.SportType, info.SubType)
		if err != nil {
			return err
		}
		change, err = db.ApplyActivityTotalsTx(ctx, tx, id, TotalsOptions{File: moving})
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			change, err = QueueWindowChangeTx(ctx, tx, change)
		}
		return err
	})
	if err != nil {
		return false, fmt.Errorf("recompute stored times: %w", err)
	}
	if !updated {
		return false, nil
	}
	return true, db.afterParserMetrics(ctx, id, change)
}

// DeleteTrimRecordsTx removes the recorded trims of an activity.
func DeleteTrimRecordsTx(ctx context.Context, tx pgx.Tx, id, userID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM activity_edits WHERE activity_id=$1 AND user_id=$2 AND edit_type=$3`,
		id, userID, editor.AuditEditTrim); err != nil {
		return fmt.Errorf("delete trim records: %w", err)
	}
	return nil
}
