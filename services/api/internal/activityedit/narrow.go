package activityedit

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Narrow returns a copy of the parsed recording data as the activity shows it
// after its trims and splits: with the stream points inside window and the
// values the trim and split operations derive from them (windowTotals): start
// and end time, elapsed and moving time, distance, speed, elevation gain and
// loss, heart rate, power (average, maximum, normalized), cadence, temperature
// and the start and end position (none when no window point has a position). A
// value the window points cannot provide (distance and speed, elevation, heart
// rate, power, cadence, temperature) keeps the parsed value, as in the edit.
//
// The governed totals the window provides (windowFileTotals: moving time,
// distance and speeds when the window's distance is known, elevation for a window
// with altitude) get origin edited in TotalsOrigins, so the metrics write
// stores them through the value decision write path
// (database.FileTotalsFromData) with the file values and origins the edit
// stored, and the value decisions are re-evaluated, not replaced. Elevation
// comes from the parsed (recorded) altitude of the window points.
//
// data must be the whole recording and stays as it is: its points are what the
// activity stores, because edits are non-destructive. The track points and laps
// of the copy stay whole; the stored track is cut when it is written
// (database.ReplaceTrackTx).
//
// A window that contains the complete parsed interval keeps the parse, with the
// session totals and the device-bounded moving time of an unedited activity. A
// window with fewer than two points fails (editor.ErrWindowTooFewPoints)
// instead of restoring the whole file. Session totals the edits do not window
// (calories, training load and other device totals) keep the parsed whole-file
// values.
//
// merged marks an activity merged from several recordings: its file holds the
// points of all of them (activityutil.FillPower).
func Narrow(recording *model.ActivityData, window editor.Window, sportType, subType string, merged bool) (*model.ActivityData, error) {
	data := new(*recording)
	timing := editor.ParsedTiming(recording)
	window = window.Within(timing.Window)
	// The parsed points are stored later and keep their power.
	filled := slices.Clone(data.Streams)
	window.FillPower(filled, model.NewRecordingKind(merged, sportType))
	points := window.Filter(filled)
	if len(points) == len(data.Streams) && len(points) >= 2 && window.Contains(data.StartedAt) && window.Contains(data.EndedAt) {
		return data, nil
	}
	w, err := windowTotals(filled, points, sportType, subType)
	if err != nil {
		return nil, err
	}

	data.Streams = window.Filter(data.Streams)
	w.ApplyTiming(window, timing)
	data.ExportedMovingTimeS = nil
	data.TimerTimeS = w.TimerS
	data.StartedAt = w.StartedAt
	data.EndedAt = w.EndedAt
	data.ElapsedTimeS = w.ElapsedS
	data.MovingTimeS = w.MovingS
	data.TotalsOrigins.MovingTime = model.OriginEdited
	data.TotalsOrigins.MovingTimeIsElapsedFallback = false
	if w.DistanceM != nil {
		data.DistanceM, data.AvgSpeedMS, data.MaxSpeedMS = *w.DistanceM, w.AvgSpeedMS, w.MaxSpeedMS
		data.TotalsOrigins.Distance = model.OriginEdited
	}
	if gain, loss, ok := ElevationTotals(points); ok {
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
		data.NormalizedPowerW = 0
		if w.NormalizedPW != nil {
			data.NormalizedPowerW = *w.NormalizedPW
		}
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
	return data, nil
}
