package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// The initial post-commit write can still publish a partial companion on a
// lookup error. A durable refresh must retry until the snapshots are complete.
func (h *Handler) writeFusionMeta(cleanupCtx context.Context, freshMerged *model.Activity, requireComplete bool) error {
	if h.ShadowFS == nil {
		return nil
	}
	memberships, err := h.DB.GetFusionMembershipsForMerged(cleanupCtx, freshMerged.ID)
	if err != nil {
		if requireComplete {
			return err
		}
		slog.Warn("fusion companion: missing sources", "id", freshMerged.ID, "error", err)
	}
	sourceIDs := make([]string, len(memberships))
	for i, m := range memberships {
		sourceIDs[i] = m.SourceID
	}
	titles, err := h.DB.GetActivityTitles(cleanupCtx, sourceIDs)
	if err != nil {
		if requireComplete {
			return err
		}
		slog.Warn("fusion companion: missing source titles", "id", freshMerged.ID, "error", err)
	}
	snapshots := make([]sidecar.FusionMemberSnapshot, len(memberships))
	for i, m := range memberships {
		snapshots[i] = sidecar.FusionMemberSnapshot{
			SourceID:    m.SourceID,
			SourceTitle: titles[m.SourceID],
			FieldKey:    m.FieldKey,
		}
	}
	editData, err := h.DB.GetLatestEditData(cleanupCtx, freshMerged.ID, "fusion_merge")
	if err != nil {
		if requireComplete {
			return err
		}
		slog.Warn("fusion companion: missing edit data", "id", freshMerged.ID, "error", err)
	}
	meta := sidecar.GenerateMetaFusion(freshMerged.ID, freshMerged, snapshots, editData)
	return sidecar.WriteMetaCompanionFor(cleanupCtx, h.ShadowFS, h.DB, freshMerged.UserID, freshMerged.ID, freshMerged.FileID, meta)
}

func fusionActivitySchemaTagsInput(format, source string, activity *model.Activity) shadowfs.ActivitySchemaTagsInput {
	input := shadowfs.ActivitySchemaTagsInput{
		Format: format,
		Source: source,
	}
	if activity == nil {
		return input
	}
	input.StartedAt = activity.StartedAt
	input.SportType = activity.SportType
	if activity.SubType != nil {
		input.SubType = *activity.SubType
	}
	input.IsElectric = activity.IsElectric
	input.IsIndoor = activity.IsIndoor
	input.IsVirtual = activity.IsVirtual
	input.IsCommute = activity.IsCommute
	if activity.Title != nil {
		input.Title = *activity.Title
	}
	if activity.StartCity != nil {
		input.City = *activity.StartCity
	}
	if activity.StartCountry != nil {
		input.Country = *activity.StartCountry
	}
	if activity.ElapsedTimeS != nil {
		input.ElapsedTimeS = *activity.ElapsedTimeS
	}
	if activity.DistanceM != nil {
		input.DistanceM = *activity.DistanceM
	}
	if activity.ElevationGainM != nil {
		input.ElevationGainM = *activity.ElevationGainM
	}
	return input
}

// Capture the result's current stream revision under the postprocessing
// lock. The originals are optional metadata donors, never a second timeline.
func (h *Handler) fitLevelMerge(ctx context.Context, p fusionFinalizeParams) ([]fusionWarning, error) {
	if h.ShadowFS == nil {
		return nil, fmt.Errorf("file storage unavailable")
	}
	id, user := p.merged.ID, p.userID
	// The protected reads and file-store writes still need a pool slot.
	unlock, err := h.DB.AcquireActivityPostProcessLocks(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	defer unlock()
	var rev int64
	if err := h.DB.Pool.QueryRow(ctx, `SELECT streams_rev FROM activities WHERE id=$1 AND user_id=$2 AND file_id IS NULL`, id, user).Scan(&rev); err != nil {
		return nil, err
	}
	act, err := h.DB.GetActivity(ctx, id)
	if err != nil {
		return nil, err
	}
	if act == nil || act.UserID != user || act.EndedAt == nil {
		return nil, fmt.Errorf("merged recording unavailable")
	}
	points, err := h.DB.GetStreamPoints(ctx, id)
	if err != nil {
		return nil, err
	}
	events, err := h.fusionTimerEvents(ctx, act)
	if err != nil {
		return nil, err
	}
	session, err := buildFusionFITSession(act)
	if err != nil {
		return nil, err
	}
	build := func() *fusion.FITRecording {
		records := make([]proto.Message, 0, len(points))
		developerPower := make(map[int]float64)
		extra := events
		for _, s := range points {
			if s.Time.Before(act.StartedAt) || s.Time.After(*act.EndedAt) {
				continue
			}
			if watts := activityutil.DeveloperPower(s.DeveloperFields); watts != nil {
				developerPower[len(records)] = *watts
			}
			records = append(records, fusionFITRecord(s))
			if s.Heading != nil {
				g := mesgdef.NewGpsMetadata(nil)
				g.Timestamp = s.Time
				g.SetHeadingScaled(float64(*s.Heading))
				extra = append(extra, g.ToMesg(nil))
			}
		}
		// Use the effective end, including unsampled recording time.
		sess := mesgdef.NewSession(&session)
		sess.Timestamp = *act.EndedAt
		activity := buildFITActivity(act, 1)
		wrapper := mesgdef.NewActivity(&activity)
		wrapper.Timestamp = *act.EndedAt
		r := fusion.NewFITRecording(buildFITFileId(act), sess.ToMesg(nil), wrapper.ToMesg(nil), records, extra)
		r.SetDeveloperPower(developerPower)
		return r
	}
	recording := build()
	var warnings []fusionWarning
	for _, original := range p.originals {
		if err := h.addFusionOriginal(ctx, recording, p.userID, original); err != nil {
			slog.Warn("fusion-merge: source metadata unavailable", "error", err)
			if len(warnings) == 0 {
				warnings = append(warnings, fusionWarning{Code: "file_details_incomplete", Message: "Some original FIT metadata could not be included in the merged file."})
			}
		}
	}
	data, err := recording.Encode()
	if err != nil {
		// A malformed developer definition must not prevent a stream-only file.
		data, err = build().Encode()
		if err != nil {
			return nil, err
		}
		warnings = []fusionWarning{{Code: "file_details_missing", Message: "Original FIT metadata could not be encoded. The file contains the merged measurements."}}
	}
	// Validate with the same parser and assignment projection used by metrics
	// replay. Session fields not yet expressible by this synthetic original
	// must not turn a later reprocess into a destructive metadata update.
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	filename := hash + ".fit"
	parsed, err := parseFITForReprocess(data, filename)
	if err != nil {
		return nil, fmt.Errorf("parse fused FIT: %w", err)
	}
	if act.TotalMovingTimeS != nil && (parsed.ExportedMovingTimeS == nil || act.MovingTimeS == nil || *parsed.ExportedMovingTimeS != *act.MovingTimeS) {
		return nil, fmt.Errorf("fused FIT would change effective moving time")
	}
	changed, err := h.DB.FusionFITReplayChanges(ctx, user, id, parsed, sessionOnlyCOALESCECols)
	if err != nil {
		return nil, fmt.Errorf("check fused FIT metadata: %w", err)
	}
	if len(changed) != 0 {
		return nil, fmt.Errorf("fused FIT would change stored metadata: %v", changed)
	}
	rec, err := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID: user, FileType: "activity", ContentType: "application/octet-stream", FileName: filename,
		SizeBytes: int64(len(data)), FileHash: hash, ParentType: new("activity"), ParentID: &id,
		Tags: shadowfs.ActivitySchemaTags(fusionActivitySchemaTagsInput("fit", "fusion_merge", act)),
	}, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("store fused FIT: %w", err)
	}
	hasEdits := true
	linked, err := h.DB.LinkActivityOriginalFileWithOptions(ctx, database.ActivityOriginalLink{
		UserID:            user,
		ActivityID:        id,
		FileID:            rec.ID,
		Format:            "fit",
		FileHash:          &hash,
		HasEdits:          &hasEdits,
		OnlyIfUnlinked:    true,
		RequireStreamsRev: &rev,
		RequireStartedAt:  &act.StartedAt,
		RequireEndedAt:    act.EndedAt,
		CheckTimerTime:    true,
		RequireTimerTimeS: act.TimerTimeS,
	})
	// An ambiguous transport error can follow a committed update. Never
	// delete a potentially attached file on that path.
	var serverError *pgconn.PgError
	if err != nil && !errors.As(err, &serverError) {
		return nil, fmt.Errorf("attach fused FIT: %w", err)
	}
	if err != nil || !linked {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if delErr := h.ShadowFS.Delete(cleanup, user, rec.ID); delErr != nil {
			slog.Warn("fusion-merge: cleanup unattached FIT failed", "error", delErr)
		}
		if err != nil {
			return nil, fmt.Errorf("attach fused FIT: %w", err)
		}
		return nil, fmt.Errorf("merged recording changed before attachment")
	}
	return warnings, nil
}

// A replacement original must retain the selected session values: a metrics
// replay treats an absent field as missing, not as permission to keep the row.
// Refuse a lossy attachment rather than manufacture a new original that cannot
// represent the stored values.
func buildFusionFITSession(act *model.Activity) (proto.Message, error) {
	base := buildFITSession(act)
	sess := mesgdef.NewSession(&base)
	if minimum := act.MinHeartRate; minimum != nil {
		if *minimum < 0 || *minimum >= int(basetype.Uint8Invalid) {
			return proto.Message{}, fmt.Errorf("minimum heart rate cannot be represented in a fused FIT")
		}
		sess.MinHeartRate = uint8(*minimum)
	}
	if altitude := act.AvgAltitudeM; altitude != nil {
		raw := math.Round((*altitude + 500) * 5)
		// The database stores REAL; preserve its exact stored precision, not
		// a different double-precision spelling of the same value.
		if !(raw >= 0 && raw < float64(basetype.Uint32Invalid)) || float32(raw/5-500) != float32(*altitude) {
			return proto.Message{}, fmt.Errorf("average altitude cannot be represented in a fused FIT")
		}
		sess.EnhancedAvgAltitude = uint32(raw)
	}
	if laps := act.NumLaps; laps != nil {
		if *laps < 0 || *laps >= int32(basetype.Uint16Invalid) {
			return proto.Message{}, fmt.Errorf("lap count cannot be represented in a fused FIT")
		}
		sess.NumLaps = uint16(*laps)
	}
	if work := act.TotalWorkJ; work != nil {
		// Both the stored value and the parser use int32; a nonnegative
		// value fits in the FIT uint32 without reaching its invalid sentinel.
		if *work < 0 {
			return proto.Message{}, fmt.Errorf("total work cannot be represented in a fused FIT")
		}
		sess.TotalWork = uint32(*work)
	}
	if rawMoving := act.TotalMovingTimeS; rawMoving != nil {
		// The raw device total and evaluated movement are different stored
		// values. FIT has just one moving-time field to represent both.
		ms := math.Round(*rawMoving * 1000)
		seconds := ms / 1000
		if !(*rawMoving >= 0 && ms < float64(basetype.Uint32Invalid)) ||
			float32(seconds) != float32(*rawMoving) || sess.TotalMovingTime == basetype.Uint32Invalid ||
			math.Round(seconds) != float64(sess.TotalMovingTime)/1000 || seconds > float64(exportWindow(act).Elapsed()) {
			return proto.Message{}, fmt.Errorf("raw and effective moving time cannot both be represented in a fused FIT")
		}
		sess.TotalMovingTime = uint32(ms)
	}
	if calories := act.TotalCalories; calories != nil {
		if *calories < 0 || *calories >= int(basetype.Uint16Invalid) {
			return proto.Message{}, fmt.Errorf("calories cannot be represented in a fused FIT")
		}
		sess.TotalCalories = uint16(*calories)
	}
	for _, field := range []struct {
		value *float64
		raw   *uint8
	}{
		{act.AerobicTrainingEffect, &sess.TotalTrainingEffect},
		{act.AnaerobicTrainingEffect, &sess.TotalAnaerobicTrainingEffect},
	} {
		if field.value == nil {
			continue
		}
		raw := math.Round(*field.value * 10)
		if !(raw >= 0 && raw < float64(basetype.Uint8Invalid)) || math.Abs(raw/10-*field.value) > 1e-9 {
			return proto.Message{}, fmt.Errorf("training effect cannot be represented in a fused FIT")
		}
		*field.raw = uint8(raw)
	}
	return sess.ToMesg(nil), nil
}

// Use the identity captured with the streams. An original can have been
// replaced or removed by the time the result is being attached.
func (h *Handler) addFusionOriginal(ctx context.Context, r *fusion.FITRecording, userID string, original fusionOriginal) error {
	a := original.source
	if a.FileID == nil || a.FileHash == nil || (a.OriginalFileFormat != nil && *a.OriginalFileFormat != "" && *a.OriginalFileFormat != "fit") {
		return fmt.Errorf("no original FIT")
	}
	rc, err := h.ShadowFS.Get(ctx, userID, *a.FileID)
	if err != nil {
		return err
	}
	defer rc.Close()
	const maxFITSize = 50 << 20
	raw, err := io.ReadAll(io.LimitReader(rc, maxFITSize+1))
	if err != nil {
		return err
	}
	if len(raw) > maxFITSize || fmt.Sprintf("%x", sha256.Sum256(raw)) != *a.FileHash {
		return fmt.Errorf("original size or identity mismatch")
	}
	return r.AddOriginal(raw, original.windows)
}

func (h *Handler) fusionTimerEvents(ctx context.Context, a *model.Activity) ([]proto.Message, error) {
	if a.TimerTimeS == nil {
		return nil, nil
	}
	rows, err := h.DB.Pool.Query(ctx, `SELECT timestamp,event_type,event_group,data FROM activity_events
  WHERE activity_id=$1 AND event=0 AND timestamp BETWEEN $2 AND $3 ORDER BY timestamp,event_type DESC`, a.ID, a.StartedAt, *a.EndedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []proto.Message
	for rows.Next() {
		ev := mesgdef.NewEvent(nil)
		ev.Event = typedef.EventTimer
		var kind int16
		var group *int16
		var data *int64
		if err := rows.Scan(&ev.Timestamp, &kind, &group, &data); err != nil {
			return nil, err
		}
		ev.EventType = typedef.EventType(kind)
		if group != nil {
			ev.EventGroup = uint8(*group)
		}
		if data != nil {
			ev.Data = uint32(*data)
		}
		events = append(events, ev.ToMesg(nil))
	}
	return events, rows.Err()
}

// Fusion exposes additional selectable channels beyond the standard export.
func fusionFITRecord(s model.StreamPoint) proto.Message {
	base := buildFITRecord(s)
	rec := mesgdef.NewRecord(&base)
	if s.GpsAccuracyM != nil {
		rec.GpsAccuracy = uint8(*s.GpsAccuracyM)
	}
	if s.GroundContactTimeMs != nil {
		rec.SetStanceTimeScaled(float64(*s.GroundContactTimeMs))
	}
	if s.VerticalOscillationMm != nil {
		rec.SetVerticalOscillationScaled(float64(*s.VerticalOscillationMm))
	}
	if s.StanceTimePercent != nil {
		rec.SetStanceTimePercentScaled(float64(*s.StanceTimePercent))
	}
	if s.StepLengthMm != nil {
		rec.SetStepLengthScaled(*s.StepLengthMm)
	}
	if s.LeftRightBalance != nil {
		rec.LeftRightBalance = typedef.LeftRightBalance(*s.LeftRightBalance)
	}
	if s.LeftTorqueEffectivenessPct != nil {
		rec.SetLeftTorqueEffectivenessScaled(*s.LeftTorqueEffectivenessPct)
	}
	if s.RightTorqueEffectivenessPct != nil {
		rec.SetRightTorqueEffectivenessScaled(*s.RightTorqueEffectivenessPct)
	}
	if s.LeftPedalSmoothnessPct != nil {
		rec.SetLeftPedalSmoothnessScaled(*s.LeftPedalSmoothnessPct)
	}
	if s.RightPedalSmoothnessPct != nil {
		rec.SetRightPedalSmoothnessScaled(*s.RightPedalSmoothnessPct)
	}
	return rec.ToMesg(nil)
}
