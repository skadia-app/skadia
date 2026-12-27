package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RecordingRows selects complete groups. An empty slice clears a selected group.
type RecordingRows struct {
	Details         bool
	Sensors         bool // Includes developer apps.
	RRIntervals     bool
	Dive            bool
	Bulk            bool
	tolerateInvalid bool
	replayUnbatched bool
}

// AllRecordingRows is the selection for an import or a newly restored activity.
// A malformed optional group must not indefinitely block the recording.
func AllRecordingRows() RecordingRows {
	return RecordingRows{Details: true, Sensors: true, RRIntervals: true, Dive: true, tolerateInvalid: true}
}

// RecordingWrite identifies the recheck covered by the caller's totals pass.
type RecordingWrite struct {
	requestedAt    time.Time
	SkippedSensors bool
	SkippedApps    bool
}

// RetryDeadlock waits before replaying an aborted transaction. The caller must
// restore any in-memory changes before retrying and keep callbacks outside.
func RetryDeadlock(ctx context.Context, err error, attempt int) bool {
	if !IsDeadlock(err) || attempt >= 3 {
		return false
	}
	delay := (20 * time.Millisecond) << attempt
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay + rand.N(delay)):
		return true
	}
}

// ReplaceRecordingRows commits all selected groups together. For a divided
// recording, only the session zones belong to the part shown. The caller
// serializes changes to an existing recording with the post-process lock.
func (db *DB) ReplaceRecordingRows(ctx context.Context, userID, id string, data, shown *model.ActivityData, rows RecordingRows) (RecordingWrite, error) {
	if !rows.Details && !rows.Sensors && !rows.RRIntervals && !rows.Dive {
		return RecordingWrite{}, nil
	}
	for attempt := 0; ; attempt++ {
		var result RecordingWrite
		err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
			return rows.writeAndQueueRecordingTx(ctx, tx, userID, id, data, shown, &result)
		})
		if err == nil {
			return result, nil
		}
		// A parameter encoding failure during batch preparation may
		// close the pipeline before the savepoint can be restored. In
		// that case the entire transaction was lost. Replay once, using
		// individual statements so encoding happens before transmission.
		if prep, ok := errors.AsType[pgx.ErrPreprocessingBatch](err); ok && rows.tolerateInvalid && !rows.replayUnbatched && recordingDataError(prep) == "encode" && ctx.Err() == nil {
			rows.replayUnbatched = true
			continue
		}
		if !RetryDeadlock(ctx, err, attempt) {
			return RecordingWrite{}, fmt.Errorf("replace recording rows: %w", err)
		}
	}
}

func (rows RecordingRows) writeAndQueueRecordingTx(ctx context.Context, tx pgx.Tx, userID, id string, data, shown *model.ActivityData, result *RecordingWrite) error {
	var owned string
	if err := tx.QueryRow(ctx, `SELECT id FROM activities WHERE id=$1 AND user_id=$2 FOR KEY SHARE`, id, userID).Scan(&owned); err != nil {
		return err
	}
	var err error
	*result, err = replaceRecordingRowsTx(ctx, tx, id, data, shown, rows)
	if err != nil || (!rows.Details && !rows.Sensors) {
		return err
	}
	if _, err = enqueueValueRecheckIDsTx(ctx, tx, []string{id}, rows.Bulk); err != nil {
		return err
	}
	// Keep the crash recovery request out of the sweep while the caller
	// checks totals. A new request resets retry_at and changes requested_at.
	return tx.QueryRow(ctx, `UPDATE activity_derived_recompute_queue q
 SET retry_at = `+recordingRecoverySQL+` WHERE activity_id=$1
 RETURNING requested_at`, id).Scan(&result.requestedAt)
}

// recordingBatch retains group boundaries for the exceptional case where a
// data error requires replay. The normal path sends just one batch.
type recordingBatch struct {
	pgx.Batch
	groups []recordingGroup
}

type recordingGroup struct {
	name string
	end  int
}

func (b *recordingBatch) end(name string) {
	if len(b.groups) == 0 || b.groups[len(b.groups)-1].end != b.Len() {
		b.groups = append(b.groups, recordingGroup{name, b.Len()})
	}
}

func replaceRecordingRowsTx(ctx context.Context, tx pgx.Tx, id string, data, shown *model.ActivityData, rows RecordingRows) (RecordingWrite, error) {
	b := rows.recordingBatch(id, normalizedRecording(data), shown)
	if rows.replayUnbatched {
		return b.replay(ctx, tx, id, data.RRIntervals, true)
	}
	write := func(q pgx.Tx) error {
		if b.Len() > 0 {
			if err := q.SendBatch(ctx, &b.Batch).Close(); err != nil {
				return err
			}
		}
		if rows.RRIntervals {
			return replaceRRIntervalsTx(ctx, q, id, data.RRIntervals)
		}
		return nil
	}
	if !rows.tolerateInvalid {
		return RecordingWrite{}, write(tx)
	}
	err, fatal := RunOptionalStep(ctx, tx, write)
	if fatal != nil {
		return RecordingWrite{}, fatal
	}
	if recordingDataError(err) == "" {
		return RecordingWrite{}, err
	}
	return b.replay(ctx, tx, id, data.RRIntervals, false)
}

func recordingDataError(err error) string {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		if strings.HasPrefix(pe.Code, "22") || strings.HasPrefix(pe.Code, "23") {
			return pe.Code
		}
		return ""
	}
	// Parameter encoding errors have no SQLSTATE or exported error type.
	for ; err != nil; err = errors.Unwrap(err) {
		if strings.HasPrefix(err.Error(), "failed to encode args[") {
			return "encode"
		}
	}
	return ""
}

func (g recordingGroup) insert(ctx context.Context, tx pgx.Tx, id string, batch *pgx.Batch, rr []uint16, unbatched bool) error {
	if g.name == "rr_intervals" {
		return replaceRRIntervalsTx(ctx, tx, id, rr)
	}
	if !unbatched {
		return tx.SendBatch(ctx, batch).Close()
	}
	for _, stmt := range batch.QueuedQueries {
		if _, err := tx.Exec(ctx, stmt.SQL, stmt.Arguments...); err != nil {
			return err
		}
	}
	return nil
}

func (b *recordingBatch) replay(ctx context.Context, tx pgx.Tx, id string, rr []uint16, unbatched bool) (RecordingWrite, error) {
	// Clear the previous recording even when a group of the new one cannot
	// be represented. Never leave rows belonging to the displaced file.
	var result RecordingWrite
	start := 0
	for _, g := range b.groups {
		batch := &pgx.Batch{}
		for _, q := range b.QueuedQueries[start:g.end] {
			batch.Queue(q.SQL, q.Arguments...)
		}
		start = g.end
		if g.name == "clear" {
			if err := tx.SendBatch(ctx, batch).Close(); err != nil {
				return RecordingWrite{}, err
			}
			continue
		}
		err, fatal := RunOptionalStep(ctx, tx, func(q pgx.Tx) error {
			return g.insert(ctx, q, id, batch, rr, unbatched)
		})
		if fatal != nil {
			return RecordingWrite{}, fatal
		}
		if err == nil {
			continue
		}
		code := recordingDataError(err)
		if code == "" {
			return RecordingWrite{}, err
		}
		logSkippedRecordingGroup(id, g.name, code, err)
		switch g.name {
		case "sensors":
			result.SkippedSensors = true
		case "developer_apps":
			result.SkippedApps = true
		}
	}
	return result, nil
}

func (rows RecordingRows) recordingBatch(id string, data, shown *model.ActivityData) *recordingBatch {
	b := &recordingBatch{}
	batch := &b.Batch
	if rows.Sensors {
		batch.Queue("DELETE FROM activity_sensors WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_developer_apps WHERE activity_id=$1", id)
	}
	if rows.Dive {
		batch.Queue("DELETE FROM activity_dive_gases WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_dive_settings WHERE activity_id=$1", id)
	}
	if rows.Details {
		queueDeleteRecordedTimeInZones(batch, id, shown.Partial && len(shown.TimeInZoneData) == 0)
		batch.Queue("DELETE FROM activity_laps WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_segment_laps WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_splits WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_split_summaries WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_lengths WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_climb_pro_events WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_events WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_sets WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_jumps WHERE activity_id=$1", id)
		batch.Queue("DELETE FROM activity_hr_data WHERE activity_id=$1", id)
	}
	b.end("clear")
	if rows.Sensors {
		queueSensors(batch, id, data.Sensors)
		b.end("sensors")
		queueDeveloperApps(batch, id, data.DeveloperApps)
		b.end("developer_apps")
	}
	if rows.Dive {
		if data.DiveSettings != nil {
			queueDiveSettings(batch, id, *data.DiveSettings)
		}
		b.end("dive_settings")
		for _, gas := range data.DiveGases {
			queueDiveGas(batch, id, gas)
		}
		b.end("dive_gases")
	}
	if rows.Details {
		b.queueRecordingDetails(id, data, shown)
	}
	if rows.RRIntervals {
		b.groups = append(b.groups, recordingGroup{"rr_intervals", b.Len()})
	}
	return b
}

func (b *recordingBatch) queueRecordingDetails(id string, data, shown *model.ActivityData) {
	batch := &b.Batch
	queueLaps(batch, id, data.Laps, true)
	for i := range data.Laps {
		lap := &data.Laps[i].ID
		queueTimeInZones(batch, id, lap, nil, data.LapTimeInZones[*lap])
	}
	b.end("laps")
	queueActivitySegmentLaps(batch, id, data.SegmentLaps)
	for i := range data.SegmentLaps {
		segment := &data.SegmentLaps[i].ID
		queueTimeInZones(batch, id, nil, segment, data.SegmentLapTimeInZones[*segment])
	}
	b.end("segment_laps")
	queueTimeInZones(batch, id, nil, nil, shown.TimeInZoneData)
	b.end("session_zones")
	queueSplits(batch, id, data.Splits)
	b.end("splits")
	queueSplitSummaries(batch, id, data.SplitSummaries)
	b.end("split_summaries")
	queueLengths(batch, id, data.Lengths)
	b.end("lengths")
	queueClimbProEvents(batch, id, data.ClimbProEvents)
	b.end("climbs")
	queueActivityEvents(batch, id, data.Events)
	b.end("events")
	queueActivitySets(batch, id, data.Sets)
	b.end("sets")
	queueActivityJumps(batch, id, data.Jumps)
	b.end("jumps")
	queueActivityHrData(batch, id, data.HrData)
	b.end("hr_data")
}

func logSkippedRecordingGroup(id, group, code string, err error) {
	logger := slog.With("activity_id", id, "group", group, "sqlstate", code)
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		if pe.ConstraintName != "" {
			logger = logger.With("constraint", pe.ConstraintName)
		}
		if pe.ColumnName != "" {
			logger = logger.With("column", pe.ColumnName)
		}
	}
	logger.Warn("skipping invalid recording group")
}
