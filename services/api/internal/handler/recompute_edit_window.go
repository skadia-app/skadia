package handler

import (
	"context"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// keepStoredEditWindow narrows re-parsed data to the window the user trimmed
// or split the activity to, so a reprocess does not restore the whole file.
// Activities without trims or splits keep the parse unchanged.
func (h *Handler) keepStoredEditWindow(ctx context.Context, activityID, userID string, data *model.ActivityData, sportType, subType string, merged bool) error {
	window, edited, err := database.ActivityEditWindow(ctx, h.DB.Pool, activityID, userID)
	if err != nil || !edited {
		return err
	}
	if err := applyEditWindow(data, window, sportType, subType, merged); err != nil {
		return fmt.Errorf("activity %s: %w", activityID, err)
	}
	return nil
}

// applyEditWindow rewrites the window-dependent values of data with
// windowTotals over the stream points inside window, the values the trim and
// split operations write: start and end time, elapsed and moving time,
// distance, speed, elevation gain and loss, heart rate, power (average,
// maximum, normalized), cadence, temperature and the start and end position
// (none when no window point has a position). A value the window points cannot
// provide (distance and speed, elevation, heart rate, power, cadence,
// temperature) keeps the parsed value, as in the edit.
//
// The governed totals the window provides (windowFileTotals: moving time,
// distance and speeds for a positive window distance, elevation for a window
// with altitude) get origin edited in data.TotalsOrigins, so the metrics
// write stores them through the value decision write path
// (database.FileTotalsFromData) with the file values and origins the edit
// stored, and the value decisions are re-evaluated, not replaced. Elevation
// comes from the parsed (recorded) altitude of the window points.
//
// A window that contains the complete parsed interval keeps
// the parse, with the session totals and the device-bounded moving time of an
// unedited activity. A window with fewer than two points fails
// (editor.ErrWindowTooFewPoints) instead of restoring the whole file.
//
// merged marks an activity merged from several recordings: its file holds the
// points of all of them (activityutil.FillPower).
//
// Streams, track points and laps stay whole: edits are non-destructive and
// the stored streams keep the full recording; the stored track is cut when it
// is written (database.ReplaceTrackTx). Session totals the edits do not
// window (calories, training load and other device totals) keep the parsed
// whole-file values.
func applyEditWindow(data *model.ActivityData, window editor.Window, sportType, subType string, merged bool) error {
	window = window.Within(editor.ParsedTiming(data).Window)
	// The parsed points are stored later and keep their power.
	filled := slices.Clone(data.Streams)
	window.FillPower(filled, model.NewRecordingKind(merged, sportType))
	points := window.Filter(filled)
	if len(points) == len(data.Streams) && len(points) >= 2 && window.Contains(data.StartedAt) && window.Contains(data.EndedAt) {
		return nil
	}
	w, err := windowTotals(points, sportType, subType)
	if err != nil {
		return err
	}

	w.ApplyTiming(window, editor.ParsedTiming(data))
	data.ExportedMovingTimeS = nil
	data.TimerTimeS = w.TimerS
	data.StartedAt = w.StartedAt
	data.EndedAt = w.EndedAt
	data.ElapsedTimeS = w.ElapsedS
	data.MovingTimeS = w.MovingS
	data.TotalsOrigins.MovingTime = model.OriginEdited
	data.TotalsOrigins.MovingTimeIsElapsedFallback = false
	if w.DistanceM > 0 {
		data.DistanceM, data.AvgSpeedMS, data.MaxSpeedMS = w.DistanceM, w.AvgSpeedMS, w.MaxSpeedMS
		data.TotalsOrigins.Distance = model.OriginEdited
	}
	if gain, loss, ok := windowElevationTotals(points); ok {
		data.ElevationGainM, data.ElevationLossM = *gain, *loss
		data.TotalsOrigins.Elevation = model.OriginEdited
	}
	if w.AvgHR != nil {
		data.AvgHeartRate = *w.AvgHR
	}
	if w.MaxHR != nil {
		data.MaxHeartRate = *w.MaxHR
	}
	if w.AvgPW != nil {
		data.AvgPowerW, data.AvgPowerValid = *w.AvgPW, true
		data.NormalizedPowerW = derefFloat(w.NormalizedPW)
	}
	if w.MaxPW != nil {
		data.MaxPowerW, data.MaxPowerValid = *w.MaxPW, true
	}
	if w.AvgCad != nil {
		data.AvgCadence = *w.AvgCad
	}
	if w.AvgTemp != nil {
		data.AvgTemperatureC = *w.AvgTemp
	}
	// A track needs two positions (database.beginTrackWriteTx).
	positions := 0
	for _, p := range points {
		if p.Lat != nil && p.Lng != nil {
			positions++
		}
	}
	data.HasGPS = data.HasGPS && positions >= 2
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
