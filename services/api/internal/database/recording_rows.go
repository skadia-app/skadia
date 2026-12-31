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
	KeepLapsIfEmpty bool // A details-only refresh can lack lap evidence.
	newRecording    bool // Old groups belong to a displaced file.
	timingOnly      bool
	replayUnbatched bool
}

// AllRecordingRows is the selection for an import or a newly restored activity.
// A malformed optional group must not indefinitely block the recording.
func AllRecordingRows() RecordingRows {
	return RecordingRows{Details: true, Sensors: true, RRIntervals: true, Dive: true, newRecording: true}
}

// RecordingWrite identifies the recheck covered by the caller's totals pass.
type RecordingWrite struct {
	requestedAt      time.Time
	SkippedSensors   bool
	SkippedApps      bool
	SkippedDetails   bool
	SkippedIntervals bool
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
		if !rows.retry(ctx, err, attempt) {
			return RecordingWrite{}, fmt.Errorf("replace recording rows: %w", err)
		}
	}
}

// A batch encoding failure can close the connection before the savepoint
// is restored. Replay the lost transaction once with individual statements
// so parameters are encoded before transmission.
func (rows *RecordingRows) retry(ctx context.Context, err error, attempt int) bool {
	if prep, ok := errors.AsType[pgx.ErrPreprocessingBatch](err); ok && !rows.replayUnbatched && recordingDataError(prep) == "encode" && ctx.Err() == nil {
		rows.replayUnbatched = true
		return true
	}
	return RetryDeadlock(ctx, err, attempt)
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

// Each group owns its deletion as well as the rows that replace it.
// The normal path sends every group together in one batch.
type recordingBatch []recordingGroup

type recordingGroup struct {
	name    string
	clear   *pgx.QueuedQuery
	inserts pgx.Batch
}

func (b *recordingBatch) group(name, clear string, args ...any) *pgx.Batch {
	g := recordingGroup{name: name}
	if clear != "" {
		g.clear = &pgx.QueuedQuery{SQL: clear, Arguments: args}
	}
	*b = append(*b, g)
	return &(*b)[len(*b)-1].inserts
}

func replaceRecordingRowsTx(ctx context.Context, tx pgx.Tx, id string, data, shown *model.ActivityData, rows RecordingRows) (RecordingWrite, error) {
	var links deviceLinks
	if rows.Sensors {
		var err error
		if links, err = deviceLinksTx(ctx, tx, id); err != nil {
			return RecordingWrite{}, err
		}
	}
	groups := rows.recordingBatch(id, normalizedRecording(data), shown, links)
	if len(groups) == 0 {
		return RecordingWrite{}, nil
	}
	if !rows.replayUnbatched {
		err, fatal := RunOptionalStep(ctx, tx, func(q pgx.Tx) error {
			if err := groups.send(ctx, q); err != nil {
				return err
			}
			if rows.RRIntervals {
				return copyRRIntervalsTx(ctx, q, id, data.RRIntervals)
			}
			return nil
		})
		if fatal != nil {
			return RecordingWrite{}, fatal
		}
		if recordingDataError(err) == "" {
			return RecordingWrite{}, err
		}
	}
	return groups.replay(ctx, tx, id, data.RRIntervals, rows)
}

func (groups recordingBatch) send(ctx context.Context, tx pgx.Tx) error {
	batch := &pgx.Batch{}
	for _, g := range groups {
		if g.clear != nil {
			batch.Queue(g.clear.SQL, g.clear.Arguments...)
		}
		for _, stmt := range g.inserts.QueuedQueries {
			batch.Queue(stmt.SQL, stmt.Arguments...)
		}
	}
	return tx.SendBatch(ctx, batch).Close()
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

func (g *recordingGroup) clearPrevious(ctx context.Context, tx pgx.Tx) error {
	if g.clear == nil {
		return nil
	}
	_, err := tx.Exec(ctx, g.clear.SQL, g.clear.Arguments...)
	return err
}

func (g *recordingGroup) insert(ctx context.Context, tx pgx.Tx, id string, rr []uint16, unbatched bool) error {
	if g.name == "rr_intervals" {
		return copyRRIntervalsTx(ctx, tx, id, rr)
	}
	if g.inserts.Len() == 0 {
		return nil
	}
	if !unbatched {
		return tx.SendBatch(ctx, &g.inserts).Close()
	}
	for _, stmt := range g.inserts.QueuedQueries {
		if _, err := tx.Exec(ctx, stmt.SQL, stmt.Arguments...); err != nil {
			return err
		}
	}
	return nil
}

func (g *recordingGroup) replay(ctx context.Context, tx pgx.Tx, id string, rr []uint16, rows RecordingRows) (stepErr, txErr error) {
	// A replacement discards stale rows even if the new group is invalid.
	// A recompute of the same recording rolls the deletion back with the group.
	if rows.newRecording {
		if err := g.clearPrevious(ctx, tx); err != nil {
			return nil, err
		}
	}
	return RunOptionalStep(ctx, tx, func(q pgx.Tx) error {
		if !rows.newRecording {
			if err := g.clearPrevious(ctx, q); err != nil {
				return err
			}
		}
		return g.insert(ctx, q, id, rr, rows.replayUnbatched)
	})
}

func (b recordingBatch) replay(ctx context.Context, tx pgx.Tx, id string, rr []uint16, rows RecordingRows) (RecordingWrite, error) {
	var result RecordingWrite
	for i := range b {
		g := &b[i]
		err, fatal := g.replay(ctx, tx, id, rr, rows)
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
		case "rr_intervals":
			result.SkippedIntervals = true
		default:
			result.SkippedDetails = true
		}
	}
	return result, nil
}

func (rows RecordingRows) recordingBatch(id string, data, shown *model.ActivityData, links deviceLinks) recordingBatch {
	var b recordingBatch
	if rows.Sensors {
		sensors := b.group("sensors", "DELETE FROM activity_sensors WHERE activity_id=$1", id)
		queueSensors(sensors, id, data.Sensors)
		for _, link := range links.sensors {
			sensors.Queue(link.SQL, link.Arguments...)
		}
		apps := b.group("developer_apps", "DELETE FROM activity_developer_apps WHERE activity_id=$1", id)
		queueDeveloperApps(apps, id, data.DeveloperApps)
		for _, link := range links.apps {
			apps.Queue(link.SQL, link.Arguments...)
		}
	}
	if rows.Dive {
		gases := b.group("dive_gases", "DELETE FROM activity_dive_gases WHERE activity_id=$1", id)
		for _, gas := range data.DiveGases {
			queueDiveGas(gases, id, gas)
		}
		settings := b.group("dive_settings", "DELETE FROM activity_dive_settings WHERE activity_id=$1", id)
		if data.DiveSettings != nil {
			queueDiveSettings(settings, id, *data.DiveSettings)
		}
	}
	if rows.Details {
		b.queueRecordingDetails(id, data, shown, rows.KeepLapsIfEmpty)
	} else if rows.timingOnly {
		// Preserve IDs and zones of existing laps and all non-timer events.
		queueLaps(b.group("laps", ""), id, data.Laps, false)
		queueActivityEvents(b.group("events", deleteTimerEventsSQL, id, valueCheckEventTimer), id, TimerEventsDuring(data.Events, time.Time{}, time.Time{}))
	}
	if rows.RRIntervals {
		b.group("rr_intervals", "DELETE FROM activity_rr_intervals WHERE activity_id=$1", id)
	}
	return b
}

func (b *recordingBatch) queueRecordingDetails(id string, data, shown *model.ActivityData, keepLapsIfEmpty bool) {
	// Deleting the parent cascades to its own recorded zones only.
	if keepLapsIfEmpty && len(data.Laps) == 0 {
		b.group("laps", "DELETE FROM activity_time_in_zone WHERE activity_id=$1 AND lap_id IS NOT NULL", id)
	} else {
		laps := b.group("laps", "DELETE FROM activity_laps WHERE activity_id=$1", id)
		queueLaps(laps, id, data.Laps, true)
		for i := range data.Laps {
			lap := &data.Laps[i].ID
			queueTimeInZones(laps, id, lap, nil, data.LapTimeInZones[*lap])
		}
	}
	segments := b.group("segment_laps", "DELETE FROM activity_segment_laps WHERE activity_id=$1", id)
	queueActivitySegmentLaps(segments, id, data.SegmentLaps)
	for i := range data.SegmentLaps {
		segment := &data.SegmentLaps[i].ID
		queueTimeInZones(segments, id, nil, segment, data.SegmentLapTimeInZones[*segment])
	}
	if !shown.Partial || len(shown.TimeInZoneData) > 0 {
		session := b.group("session_zones", "DELETE FROM activity_time_in_zone WHERE activity_id=$1 AND lap_id IS NULL AND segment_lap_id IS NULL", id)
		queueTimeInZones(session, id, nil, nil, shown.TimeInZoneData)
	}
	queueSplits(b.group("splits", "DELETE FROM activity_splits WHERE activity_id=$1", id), id, data.Splits)
	queueSplitSummaries(b.group("split_summaries", "DELETE FROM activity_split_summaries WHERE activity_id=$1", id), id, data.SplitSummaries)
	queueLengths(b.group("lengths", "DELETE FROM activity_lengths WHERE activity_id=$1", id), id, data.Lengths)
	queueClimbProEvents(b.group("climbs", "DELETE FROM activity_climb_pro_events WHERE activity_id=$1", id), id, data.ClimbProEvents)
	queueActivityEvents(b.group("events", "DELETE FROM activity_events WHERE activity_id=$1", id), id, data.Events)
	queueActivitySets(b.group("sets", "DELETE FROM activity_sets WHERE activity_id=$1", id), id, data.Sets)
	queueActivityJumps(b.group("jumps", "DELETE FROM activity_jumps WHERE activity_id=$1", id), id, data.Jumps)
	queueActivityHrData(b.group("hr_data", "DELETE FROM activity_hr_data WHERE activity_id=$1", id), id, data.HrData)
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
