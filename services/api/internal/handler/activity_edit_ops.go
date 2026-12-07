package handler

// activity_edit_ops.go — non-destructive Trim, Split, and Merge operations.
//
// Design principles:
//   - Original stream data is never deleted (edits are logical).
//   - Every operation is recorded in the activity_edits table (audit log).
//   - For trim: update activity metadata to reflect the trimmed window.
//   - For split: create a second activity record; streams are shared via
//     the edit metadata (actual stream re-assignment is deferred to enrichment).
//   - For merge: copy selected stream columns or metadata from source→target.
//   - Every operation also appends a record to the .edits.json sidecar in S3.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// ── Trim ──────────────────────────────────────────────────────────────────────

// TrimActivity logically trims the start and/or end of an activity.
// The original streams are not deleted; the activity metadata is updated to
// reflect the new time window and recalculated metrics.
//
// The bounds must lie inside the activity's current window (its stored trims
// and splits): a trim only narrows. The window values come from
// editor.WindowMetrics, the same derivation a reprocess replays, and the
// metric update and the audit record are written together.
//
// POST /api/v1/activities/{id}/trim
// Body: { "trim_start": "RFC3339", "trim_end": "RFC3339" }
func (h *Handler) TrimActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	ctx := r.Context()

	// Ownership check.
	activity, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		slog.Error("trim: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	var req struct {
		TrimStart *string `json:"trim_start"` // RFC3339 timestamp (optional)
		TrimEnd   *string `json:"trim_end"`   // RFC3339 timestamp (optional)
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.TrimStart == nil && req.TrimEnd == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "at least one of trim_start or trim_end is required", r.URL.Path)
		return
	}

	// Serialize against a reprocess and other edits of this activity, then
	// read the activity and its window again under the lock.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		slog.Error("trim: acquire activity lock failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	defer unlock()
	activity, err = h.DB.GetActivity(ctx, activityID)
	if err != nil || activity == nil {
		slog.Error("trim: reload activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	current, err := h.currentEditWindow(ctx, activityID, userID)
	if err != nil {
		slog.Error("trim: resolve current window failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to resolve the activity's edits", r.URL.Path)
		return
	}

	// Parse timestamps.
	var trimStart, trimEnd time.Time
	if req.TrimStart != nil {
		trimStart, err = time.Parse(time.RFC3339, *req.TrimStart)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "trim_start is not a valid RFC3339 timestamp", r.URL.Path)
			return
		}
	} else {
		trimStart = activity.StartedAt
	}
	if req.TrimEnd != nil {
		trimEnd, err = time.Parse(time.RFC3339, *req.TrimEnd)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "trim_end is not a valid RFC3339 timestamp", r.URL.Path)
			return
		}
	} else if activity.EndedAt != nil {
		trimEnd = *activity.EndedAt
	} else {
		trimEnd = time.Now()
	}

	if !trimStart.Before(trimEnd) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "trim_start must be before trim_end", r.URL.Path)
		return
	}
	if (current.From != nil && trimStart.Before(*current.From)) || (current.To != nil && trimEnd.After(*current.To)) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "trim bounds must lie inside the activity's current time range", r.URL.Path)
		return
	}

	// Load stream data to recalculate metrics.
	streams, err := h.DB.GetStreamPoints(ctx, activityID)
	if err != nil {
		slog.Error("trim: get streams failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
		return
	}

	// Filter to the trimmed window and recalculate metrics.
	totals, err := editor.WindowMetrics(editor.Window{From: &trimStart, To: &trimEnd}.Filter(streams),
		activity.SportType, derefString(activity.SubType))
	if errors.Is(err, editor.ErrWindowTooFewPoints) {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable", "trim window holds fewer than 2 stream points", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("trim: window metrics failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to compute trim metrics", r.URL.Path)
		return
	}

	// Persist the metrics and the audit record together: a reprocess replays
	// the window from the audit record.
	editData, _ := json.Marshal(map[string]any{
		"trim_start": trimStart.Format(time.RFC3339Nano),
		"trim_end":   trimEnd.Format(time.RFC3339Nano),
	})
	err = pgx.BeginFunc(ctx, h.DB.Pool, func(tx pgx.Tx) error {
		if err := applyWindowTotals(ctx, tx, activityID, totals); err != nil {
			return err
		}
		return insertWindowEdit(ctx, tx, activityID, userID, editor.AuditEditTrim, editData)
	})
	if err != nil {
		slog.Error("trim: update metrics failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update activity metrics", r.URL.Path)
		return
	}
	h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")

	// Append trim edits to the S3 sidecar.
	h.appendSidecarEdits(ctx, userID, activityID, []editor.Edit{
		{
			Type:      "trim_start",
			Timestamp: req.TrimStart,
		},
		{
			Type:      "trim_end",
			Timestamp: req.TrimEnd,
		},
	})

	// Return updated activity.
	updated, err := h.DB.GetActivity(ctx, activityID)
	if err != nil || updated == nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to reload activity", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}

// applyWindowTotals writes the values of an edit window to the activity row.
// A value the window points cannot provide (distance, speed, heart rate,
// power, cadence, temperature) keeps the stored value; a zero moving time and
// a window without positions are stored as no value.
func applyWindowTotals(ctx context.Context, tx pgx.Tx, activityID string, m editor.WindowTotals) error {
	_, err := tx.Exec(ctx,
		`UPDATE activities SET
			started_at      = $2,
			ended_at        = $3,
			elapsed_time_s  = $4,
			moving_time_s   = $5,
			distance_m      = CASE WHEN $6::float8 > 0 THEN $6 ELSE distance_m END,
			avg_speed_ms    = CASE WHEN $7::float8 > 0 THEN $7 ELSE avg_speed_ms END,
			max_speed_ms    = CASE WHEN $8::float8 > 0 THEN $8 ELSE max_speed_ms END,
			avg_heart_rate  = COALESCE($9, avg_heart_rate),
			max_heart_rate  = COALESCE($10, max_heart_rate),
			avg_power_w     = COALESCE($11, avg_power_w),
			max_power_w     = COALESCE($12, max_power_w),
			avg_cadence     = COALESCE($13, avg_cadence),
			avg_temperature_c = COALESCE($14, avg_temperature_c),
			start_location  = CASE WHEN $15::float8 IS NULL THEN NULL
			                       ELSE ST_SetSRID(ST_MakePoint($16::float8, $15::float8), 4326) END,
			end_location    = CASE WHEN $17::float8 IS NULL THEN NULL
			                       ELSE ST_SetSRID(ST_MakePoint($18::float8, $17::float8), 4326) END,
			has_edits       = true
		WHERE id = $1`,
		activityID,
		m.StartedAt,
		m.EndedAt,
		m.ElapsedS,
		nilIfZero(m.MovingS),
		m.DistanceM,
		m.AvgSpeedMS,
		m.MaxSpeedMS,
		m.AvgHR,
		m.MaxHR,
		m.AvgPW,
		m.MaxPW,
		m.AvgCad,
		m.AvgTemp,
		m.StartLat, m.StartLng,
		m.EndLat, m.EndLng,
	)
	if err != nil {
		return fmt.Errorf("update window metrics: %w", err)
	}
	return nil
}

// insertWindowEdit records a trim or split in the activity_edits audit log.
func insertWindowEdit(ctx context.Context, tx pgx.Tx, activityID, userID, editType string, editData []byte) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		 VALUES ($1, $2, $3, $4)`,
		activityID, userID, editType, editData,
	); err != nil {
		return fmt.Errorf("insert %s audit record: %w", editType, err)
	}
	return nil
}

// currentEditWindow returns the window the activity covers after its stored
// trims and splits (open bounds for an unedited side), the same resolution a
// reprocess replays.
func (h *Handler) currentEditWindow(ctx context.Context, activityID, userID string) (editor.Window, error) {
	edits, err := h.DB.ListActivityWindowEdits(ctx, activityID, userID)
	if err != nil {
		return editor.Window{}, err
	}
	window, _, err := editor.ResolveWindow(edits)
	return window, err
}

// ── Split ─────────────────────────────────────────────────────────────────────

// SplitActivity splits an activity at a given timestamp.
// A new activity record is created for the second part; both activities share
// streams (the split boundary is stored in edit metadata).
//
// POST /api/v1/activities/{id}/split
// Body: { "split_at": "RFC3339" }
func (h *Handler) SplitActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Ownership check.
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("split: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	var req struct {
		SplitAt string `json:"split_at"` // RFC3339
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	splitAt, err := time.Parse(time.RFC3339, req.SplitAt)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "split_at is not a valid RFC3339 timestamp", r.URL.Path)
		return
	}

	// Serialize against a reprocess and other edits of this activity, then
	// read the activity again under the lock.
	ctx := r.Context()
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		slog.Error("split: acquire activity lock failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	defer unlock()
	activity, err = h.DB.GetActivity(ctx, activityID)
	if err != nil || activity == nil {
		slog.Error("split: reload activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}

	// Idempotency guard: check whether a split at this exact timestamp has already
	// been applied to this activity. Prevents double-splits on retried requests.
	{
		var existingCount int
		_ = h.DB.Pool.QueryRow(r.Context(),
			`SELECT COUNT(*) FROM activity_edits
			 WHERE activity_id = $1 AND user_id = $2 AND edit_type = 'split'
			   AND edit_data->>'split_at' = $3`,
			activityID, userID, req.SplitAt,
		).Scan(&existingCount)
		if existingCount > 0 {
			httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_split"})
			return
		}
	}

	// Validate that the split point falls within the activity window.
	if !splitAt.After(activity.StartedAt) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "split_at must be after activity start", r.URL.Path)
		return
	}
	if activity.EndedAt != nil && !splitAt.Before(*activity.EndedAt) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "split_at must be before activity end", r.URL.Path)
		return
	}

	// Load streams and split into two windows.
	streams, err := h.DB.GetStreamPoints(r.Context(), activityID)
	if err != nil {
		slog.Error("split: get streams failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
		return
	}

	// The stored streams keep the whole recording (trims are logical), so
	// both parts are cut from the activity's current window, resolved from
	// its stored edits exactly as a reprocess replays them: a trimmed-off
	// start or end stays off, an untrimmed side stays open.
	current, err := h.currentEditWindow(r.Context(), activityID, userID)
	if err != nil {
		slog.Error("split: resolve current window failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to resolve the activity's edits", r.URL.Path)
		return
	}
	part1Streams := editor.Window{From: current.From, To: &splitAt}.Filter(streams)
	part2Streams := editor.Window{From: &splitAt, To: current.To}.Filter(streams)

	subType := derefString(activity.SubType)
	metrics1, err := editor.WindowMetrics(part1Streams, activity.SportType, subType)
	if err != nil {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable", "split point too close to activity start (fewer than 2 stream points in part 1)", r.URL.Path)
		return
	}
	metrics2, err := editor.WindowMetrics(part2Streams, activity.SportType, subType)
	if err != nil {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable", "split point too close to activity end (fewer than 2 stream points in part 2)", r.URL.Path)
		return
	}

	// Determine suffix for the new activity title.
	origTitle := "(Teil 2)"
	if activity.Title != nil && *activity.Title != "" {
		origTitle = *activity.Title + " (Teil 2)"
	}

	// Update the original activity to part 1, create the activity for part 2
	// by copying the original's properties, and record both audit rows in one
	// transaction: a reprocess replays each part's window from its row.
	newID := uuid.New().String()
	editData, _ := json.Marshal(map[string]any{
		"split_at":        req.SplitAt,
		"new_activity_id": newID,
		"part":            1,
	})
	editData2, _ := json.Marshal(map[string]any{
		"split_at":             req.SplitAt,
		"original_activity_id": activityID,
		"part":                 2,
	})
	err = pgx.BeginFunc(ctx, h.DB.Pool, func(tx pgx.Tx) error {
		if err := applyWindowTotals(ctx, tx, activityID, metrics1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
		INSERT INTO activities (
			id, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			title, description,
			is_indoor, is_electric,
			visibility,
			enrichment_status,
			source, source_device,
			original_filename, original_file_format,
			started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m,
			avg_speed_ms, max_speed_ms,
			avg_heart_rate, max_heart_rate,
			avg_power_w, max_power_w,
			avg_cadence, avg_temperature_c,
			start_location, end_location,
			has_edits
		)
		SELECT
			$2, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type,
			fit_sport_id, fit_sub_sport_id,
			$3, description,
			is_indoor, is_electric,
			visibility,
			'pending',
			source, source_device,
			original_filename, original_file_format,
			$4, $5, $6, $7,
			$8,
			$9, $10,
			$11, $12,
			$13, $14,
			$15, $16,
			CASE WHEN $17::float8 IS NULL THEN NULL
			     ELSE ST_SetSRID(ST_MakePoint($18::float8, $17::float8), 4326) END,
			CASE WHEN $19::float8 IS NULL THEN NULL
			     ELSE ST_SetSRID(ST_MakePoint($20::float8, $19::float8), 4326) END,
			true
		FROM activities WHERE id = $1`,
			activityID, newID, origTitle,
			metrics2.StartedAt,
			metrics2.EndedAt,
			metrics2.ElapsedS,
			nilIfZero(metrics2.MovingS),
			nilIfZero(metrics2.DistanceM),
			nilIfZero(metrics2.AvgSpeedMS),
			nilIfZero(metrics2.MaxSpeedMS),
			metrics2.AvgHR, metrics2.MaxHR,
			metrics2.AvgPW, metrics2.MaxPW,
			metrics2.AvgCad, metrics2.AvgTemp,
			metrics2.StartLat, metrics2.StartLng,
			metrics2.EndLat, metrics2.EndLng,
		); err != nil {
			return fmt.Errorf("create split activity: %w", err)
		}
		if err := insertWindowEdit(ctx, tx, activityID, userID, editor.AuditEditSplit, editData); err != nil {
			return err
		}
		return insertWindowEdit(ctx, tx, newID, userID, editor.AuditEditSplit, editData2)
	})
	if err != nil {
		slog.Error("split: write parts failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to split activity", r.URL.Path)
		return
	}
	h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")

	// Mirror the source activity's primary gear assignment onto the new activity.
	// Best-effort: split should not fail if no gear was assigned. Source value
	// 'split' is informational; the row remains semantically a primary assignment.
	if _, err := h.DB.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		SELECT gen_random_uuid(), aga.user_id, $2::uuid, aga.gear_id, 'primary', 'split', 1
		FROM activity_gear_assignments aga
		WHERE aga.activity_id = $1::uuid AND aga.role_key = 'primary'
		ON CONFLICT (activity_id) WHERE role_key = 'primary' DO NOTHING
	`, activityID, newID); err != nil {
		slog.Warn("split: copy gear assignment to new activity failed", "id", activityID, "new_id", newID, "error", err)
	}

	// Copy part2 streams to the new activity.
	if err := h.DB.InsertStreams(ctx, newID, part2Streams); err != nil {
		slog.Error("split: insert streams for new activity failed", "new_id", newID, "error", err)
		// Best-effort: don't fail the entire operation but log it.
	}

	// Build track for the new activity from part2 GPS points.
	var trackPts []model.TrackPoint
	for _, p := range part2Streams {
		if p.Lat != nil && p.Lng != nil {
			trackPts = append(trackPts, model.TrackPoint{Lat: *p.Lat, Lng: *p.Lng})
		}
	}
	if len(trackPts) >= 2 {
		if err := h.DB.InsertTrack(ctx, newID, trackPts); err != nil {
			slog.Warn("split: insert track for new activity failed", "new_id", newID, "error", err)
		}
	}

	splitAtStr := req.SplitAt
	h.appendSidecarEdits(ctx, userID, activityID, []editor.Edit{
		{Type: "trim_end", Timestamp: &splitAtStr},
	})

	httputil.WriteJSON(w, http.StatusCreated, map[string]string{
		"activity_id":     activityID,
		"new_activity_id": newID,
	})
}

// nilIfZero returns nil for a zero value, for columns that store no value
// instead of zero.
func nilIfZero[T int | float64](v T) any {
	if v == 0 {
		return nil
	}
	return v
}

// mergeStreamFields copies the specified stream columns from the source activity's
// streams into the matching time slots of the target activity's streams.
// Only rows where both activities have a matching timestamp are updated.
//
// SQL string concatenation is intentional and safe: col is derived exclusively from
// the switch statement below which acts as an allowlist — no user input reaches the query.
func (h *Handler) mergeStreamFields(ctx context.Context, targetID, sourceID string, fields []string) error {
	return h.DB.WithActivityStreamsLock(ctx, targetID, func(tx pgx.Tx) error {
		return mergeStreamFieldsTx(ctx, tx, targetID, sourceID, fields)
	})
}

func mergeStreamFieldsTx(ctx context.Context, tx pgx.Tx, targetID, sourceID string, fields []string) error {
	if err := database.ConfigureStreamUpdateTx(ctx, tx); err != nil {
		return err
	}

	// Keep lat/lng paired atomically when both are requested so duplicate
	// source timestamps never synthesize a mismatched (lat, lng) coordinate.
	hasLat, hasLng := false, false
	for _, field := range fields {
		switch field {
		case "lat":
			hasLat = true
		case "lng":
			hasLng = true
		}
	}
	if hasLat && hasLng {
		if _, err := tx.Exec(ctx, `
			UPDATE activity_streams t
			SET lat = s.lat,
			    lng = s.lng
			FROM (
				SELECT DISTINCT ON (time) time, lat, lng
				FROM activity_streams
				WHERE activity_id = $2
				  AND lat IS NOT NULL
				  AND lng IS NOT NULL
				ORDER BY time, lat DESC, lng DESC
			) s
			WHERE t.activity_id = $1
			  AND t.time = s.time`,
			targetID, sourceID,
		); err != nil {
			return err
		}
	}

	for _, field := range fields {
		var col string
		switch field {
		case "hr":
			col = "heart_rate"
		case "power":
			col = "power_w"
		case "cadence":
			col = "cadence"
		case "temperature":
			col = "temperature_c"
		case "lat":
			if hasLat && hasLng {
				continue
			}
			col = "lat"
		case "lng":
			if hasLat && hasLng {
				continue
			}
			col = "lng"
		case "altitude":
			col = "altitude_m"
		case "speed":
			col = "speed_ms"
		default:
			continue
		}
		_, err := tx.Exec(ctx, `
			UPDATE activity_streams t
			SET `+col+` = s.`+col+`
			FROM (
				SELECT DISTINCT ON (time) time, `+col+`
				FROM activity_streams
				WHERE activity_id = $2
				  AND `+col+` IS NOT NULL
				ORDER BY time, `+col+` DESC
			) s
			WHERE t.activity_id = $1
			  AND t.time = s.time`,
			targetID, sourceID,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

// mergeActivityTags copies all tag associations from sourceID to targetID.
func (h *Handler) mergeActivityTags(ctx context.Context, targetID, sourceID, userID string) error {
	// Get all tag IDs from source.
	rows, err := h.DB.Pool.Query(ctx,
		`SELECT tag_id FROM activity_tags WHERE activity_id = $1`, sourceID,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	var tagIDs []string
	for rows.Next() {
		var tagID string
		if err := rows.Scan(&tagID); err != nil {
			return err
		}
		tagIDs = append(tagIDs, tagID)
	}
	rows.Close()

	if len(tagIDs) == 0 {
		return nil
	}

	// Link each tag to target (ON CONFLICT DO NOTHING to skip existing links).
	for _, tagID := range tagIDs {
		if err := h.DB.LinkActivityTag(ctx, targetID, tagID, "merge"); err != nil {
			slog.Warn("merge: link tag failed", "tag_id", tagID, "error", err)
		}
	}

	// Sync the denormalized tags TEXT[] cache on the target.
	_, _ = h.DB.Pool.Exec(ctx, `
		UPDATE activities a
		SET tags = COALESCE(
			ARRAY(
				SELECT DISTINCT t.name
				FROM activity_tags at_join
				JOIN tags t ON t.id = at_join.tag_id
				WHERE at_join.activity_id = a.id
			), '{}'::TEXT[]
		)
		WHERE a.id = $1`, targetID,
	)
	return nil
}

// ── Sidecar helpers ───────────────────────────────────────────────────────────

// appendSidecarEdits loads the existing sidecar (ShadowFS preferred, legacy S3 as fallback),
// appends the given edits, and saves it back. Errors are logged as warnings (best-effort).
func (h *Handler) appendSidecarEdits(ctx context.Context, userID, activityID string, edits []editor.Edit) {
	if h.ShadowFS == nil {
		return
	}

	// Advisory lock to serialize concurrent read-modify-write on the same activity's sidecar.
	conn, acqErr := h.DB.Pool.Acquire(ctx)
	if acqErr != nil {
		slog.Warn("edit-ops: acquire conn for advisory lock failed", "activity_id", activityID, "error", acqErr)
		return
	}
	defer conn.Release()
	lockKey := int64(fnv32a(activityID))
	if _, lockErr := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); lockErr != nil {
		slog.Warn("edit-ops: advisory lock failed", "activity_id", activityID, "error", lockErr)
		return
	}
	defer conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, lockKey) //nolint:errcheck

	// ── Load existing sidecar ──────────────────────────────────────────────
	var rawData []byte

	// Try ShadowFS first (via sidecar_file_id on the activity).
	var sidecarFileID string
	_ = h.DB.Pool.QueryRow(ctx,
		`SELECT COALESCE(sidecar_file_id::text, '') FROM activities WHERE id = $1 AND user_id = $2`,
		activityID, userID,
	).Scan(&sidecarFileID)

	if sidecarFileID != "" {
		rc, getErr := h.ShadowFS.Get(ctx, userID, sidecarFileID)
		if getErr == nil {
			rawData, _ = io.ReadAll(rc)
			rc.Close()
		}
	}

	var sidecar editor.EditSidecar
	if rawData != nil {
		if jsonErr := json.Unmarshal(rawData, &sidecar); jsonErr != nil {
			sidecar = editor.EditSidecar{Version: 1, ActivityID: activityID}
		}
	} else {
		sidecar = editor.EditSidecar{Version: 1, ActivityID: activityID}
	}
	if sidecar.Edits == nil {
		sidecar.Edits = []editor.Edit{}
	}
	sidecar.Edits = append(sidecar.Edits, edits...)
	sidecar.UpdatedAt = time.Now()
	if sidecar.CreatedAt.IsZero() {
		sidecar.CreatedAt = time.Now()
	}
	if sidecar.Version == 0 {
		sidecar.Version = 1
	}

	data, _ := json.Marshal(&sidecar)

	// ── Save sidecar via ShadowFS ────────────────────────────────────────
	// Delete the previous sidecar file to avoid orphans.
	if sidecarFileID != "" {
		if delErr := h.ShadowFS.Delete(ctx, userID, sidecarFileID); delErr != nil {
			slog.Warn("edit-ops: ShadowFS.Delete old sidecar failed", "activity_id", activityID, "file_id", sidecarFileID, "error", delErr)
		}
	}
	fileName := fmt.Sprintf("%s.edits.json", activityID)
	rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "edit",
		ContentType: "application/json",
		FileName:    fileName,
		SizeBytes:   int64(len(data)),
		ParentType:  new("activity"),
		ParentID:    &activityID,
	}, bytes.NewReader(data))
	if putErr != nil {
		slog.Warn("edit-ops: ShadowFS.Put sidecar failed", "activity_id", activityID, "error", putErr)
		return
	}
	if _, dbErr := h.DB.Pool.Exec(ctx,
		`UPDATE activities SET has_edits = true, sidecar_file_id = $1 WHERE id = $2 AND user_id = $3`,
		rec.ID, activityID, userID,
	); dbErr != nil {
		slog.Warn("edit-ops: failed to set sidecar_file_id", "activity_id", activityID, "error", dbErr)
	}
}

// fnv32a returns a stable FNV-1a hash for use as advisory lock key.
func fnv32a(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s)) //nolint:errcheck
	return h.Sum32()
}
