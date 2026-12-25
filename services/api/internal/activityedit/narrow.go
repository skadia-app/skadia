package activityedit

import (
	"cmp"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Narrow returns a copy of the parsed recording data as the activity shows it
// after its trims and splits: with the stream points inside window and the
// values the trim and split operations derive from them (windowTotals): start
// and end time, elapsed and moving time, distance, speed, elevation gain and
// loss, heart rate, power (average, maximum, normalized), cadence, temperature
// and the start and end position (none when no window point has a position).
//
// The copy has no values of the whole recording (model.PartOfRecording). A
// value the window points cannot provide is absent, unless the service that
// lists the activity names it for the same part (ApplyReported). An absent
// value leaves the stored one unchanged, as in the edit.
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
// instead of restoring the whole file.
//
// merged marks an activity merged from several recordings: its file holds the
// points of all of them (activityutil.FillPower).
func Narrow(recording *model.ActivityData, window editor.Window, sportType, subType string, merged bool) (*model.ActivityData, error) {
	timing := editor.ParsedTiming(recording)
	window = window.Within(timing.Window)
	// The parsed points are stored later and keep their power.
	filled := slices.Clone(recording.Streams)
	window.FillPower(filled, model.NewRecordingKind(merged, sportType))
	points := window.Filter(filled)
	if len(points) == len(recording.Streams) && len(points) >= 2 && window.Contains(recording.StartedAt) && window.Contains(recording.EndedAt) {
		return new(*recording), nil
	}
	w, err := windowTotals(filled, points, sportType, subType)
	if err != nil {
		return nil, err
	}

	data := recording.PartOfRecording()
	data.Streams = window.Filter(recording.Streams)
	w.ApplyTiming(window, timing)
	data.TimerTimeS = w.TimerS
	data.StartedAt = w.StartedAt
	data.EndedAt = w.EndedAt
	data.ElapsedTimeS = w.ElapsedS
	data.MovingTimeS = w.MovingS
	data.TotalsOrigins.MovingTime = model.OriginEdited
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
	if w.StartLat != nil {
		data.StartLat, data.StartLng = *w.StartLat, *w.StartLng
	}
	if w.EndLat != nil {
		data.EndLat, data.EndLng = *w.EndLat, *w.EndLng
	}
	ApplyReported(data)
	return data, nil
}

// ReportedEdgeTolerance is how far the start and the end a service lists for an
// activity can be from those of the part it is compared with. A service cuts
// between two points and rounds.
const ReportedEdgeTolerance = 30 * time.Second

// SamePeriod reports whether the time from start to end is that from first to
// last, within ReportedEdgeTolerance.
func SamePeriod(start, end, first, last time.Time) bool {
	return start.Sub(first).Abs() <= ReportedEdgeTolerance && end.Sub(last).Abs() <= ReportedEdgeTolerance
}

// ApplyReported fills values a part of a recording lacks with those a service
// lists for the activity, if both cover the same time. Otherwise the listed
// values belong to another part, or to the whole recording.
func ApplyReported(part *model.ActivityData) {
	r := part.Reported
	if r == nil || r.StartedAt.IsZero() || r.ElapsedTimeS <= 0 ||
		!SamePeriod(r.StartedAt, r.StartedAt.Add(time.Duration(r.ElapsedTimeS)*time.Second), part.StartedAt, part.EndedAt) {
		return
	}
	part.AvgHeartRate = cmp.Or(part.AvgHeartRate, r.AvgHeartRate)
	part.MaxHeartRate = cmp.Or(part.MaxHeartRate, r.MaxHeartRate)
	part.AvgCadence = cmp.Or(part.AvgCadence, r.AvgCadence)
	part.AvgTemperatureC = cmp.Or(part.AvgTemperatureC, r.AvgTemperatureC)
	part.MaxElevationM = cmp.Or(part.MaxElevationM, r.MaxElevationM)
	part.MinElevationM = cmp.Or(part.MinElevationM, r.MinElevationM)
	part.TotalCalories = cmp.Or(part.TotalCalories, r.TotalCalories)
	part.TSS = cmp.Or(part.TSS, r.TSS)
}

// WithoutRecording returns what an activity from start to end can take from a
// file with another recording of it: identity, sport and the values a service
// lists for the same part. The part was chosen on the stored recording, so
// nothing of the other one fits exactly.
func WithoutRecording(other *model.ActivityData, start, end time.Time) *model.ActivityData {
	data := &model.ActivityData{
		Partial: true, Reported: other.Reported, StartedAt: start, EndedAt: end,
		FileHash: other.FileHash, FileFormat: other.FileFormat, Source: other.Source,
		SportType: other.SportType, SubType: other.SubType,
		IsElectric: other.IsElectric, IsIndoor: other.IsIndoor, IsVirtual: other.IsVirtual, IsCommute: other.IsCommute,
	}
	ApplyReported(data)
	return data
}
