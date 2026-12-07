package handler

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// keepStoredEditWindow narrows re-parsed data to the window the user trimmed
// or split the activity to, so a reprocess does not restore the whole file.
// Activities without trims or splits keep the parse unchanged.
func (h *Handler) keepStoredEditWindow(ctx context.Context, activityID, userID string, data *model.ActivityData, sportType, subType string) error {
	edits, err := h.DB.ListActivityWindowEdits(ctx, activityID, userID)
	if err != nil {
		return err
	}
	window, ok, err := editor.ResolveWindow(edits)
	if err != nil {
		return fmt.Errorf("activity %s: %w", activityID, err)
	}
	if !ok {
		return nil
	}
	if err := applyEditWindow(data, window, sportType, subType); err != nil {
		return fmt.Errorf("activity %s: %w", activityID, err)
	}
	return nil
}

// applyEditWindow rewrites the window-dependent values of data with
// editor.WindowMetrics over the stream points inside window, the values the
// trim and split operations write: start and end time, elapsed and moving
// time, distance, speed, heart rate, power, cadence, temperature and the start
// and end position (none when no window point has a position). A value the
// window points cannot provide (distance, speed, heart rate, power, cadence,
// temperature) keeps the parsed value, as in the edit.
//
// A window that holds every parsed point is the whole recording: data keeps
// the parse, with the session totals and the device-bounded moving time of an
// unedited activity. A window with fewer than two points fails
// (editor.ErrWindowTooFewPoints) instead of restoring the whole file.
//
// Streams, track points and laps stay whole: edits are non-destructive and
// the stored streams keep the full recording. Session totals the edits do not
// window (elevation, calories, training load and other device totals) keep
// the parsed whole-file values.
func applyEditWindow(data *model.ActivityData, window editor.Window, sportType, subType string) error {
	points := window.Filter(data.Streams)
	if len(points) == len(data.Streams) && len(points) >= 2 {
		return nil
	}
	w, err := editor.WindowMetrics(points, sportType, subType)
	if err != nil {
		return err
	}

	data.StartedAt = w.StartedAt
	data.EndedAt = w.EndedAt
	data.ElapsedTimeS = w.ElapsedS
	data.MovingTimeS = w.MovingS
	if w.DistanceM > 0 {
		data.DistanceM = w.DistanceM
	}
	if w.AvgSpeedMS > 0 {
		data.AvgSpeedMS = w.AvgSpeedMS
	}
	if w.MaxSpeedMS > 0 {
		data.MaxSpeedMS = w.MaxSpeedMS
	}
	if w.AvgHR != nil {
		data.AvgHeartRate = *w.AvgHR
	}
	if w.MaxHR != nil {
		data.MaxHeartRate = *w.MaxHR
	}
	if w.AvgPW != nil {
		data.AvgPowerW = *w.AvgPW
	}
	if w.MaxPW != nil {
		data.MaxPowerW = *w.MaxPW
	}
	if w.AvgCad != nil {
		data.AvgCadence = *w.AvgCad
	}
	if w.AvgTemp != nil {
		data.AvgTemperatureC = *w.AvgTemp
	}
	// A zero position is written as no position (buildActivityMetricsUpdateSQL).
	data.StartLat, data.StartLng, data.EndLat, data.EndLng = 0, 0, 0, 0
	if w.StartLat != nil {
		data.StartLat, data.StartLng = *w.StartLat, *w.StartLng
	}
	if w.EndLat != nil {
		data.EndLat, data.EndLng = *w.EndLat, *w.EndLng
	}
	return nil
}
