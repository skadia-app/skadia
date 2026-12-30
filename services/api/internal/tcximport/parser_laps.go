package tcximport

import (
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// timeBounds are the times a recording covers. Laps and points outside them
// were written with a wrong clock.
type timeBounds struct{ first, last time.Time }

func (b timeBounds) contains(t time.Time) bool {
	return !t.IsZero() && !t.Before(b.first) && !t.After(b.last)
}

func (b timeBounds) within(points []model.StreamPoint) []model.StreamPoint {
	var kept []model.StreamPoint
	for i := range points {
		if b.contains(points[i].Time) {
			kept = append(kept, model.StreamPoint{Time: points[i].Time})
		}
	}
	return kept
}

// recordingBounds judges all laps together: one lap can consist of a single
// point and has nothing to compare it with. A lap without points counts with
// its start and end.
func recordingBounds(laps []tcxLap) timeBounds {
	var times []model.StreamPoint
	add := func(t time.Time) { times = append(times, model.StreamPoint{Time: t}) }
	for i := range laps {
		if start, err := time.Parse(time.RFC3339Nano, laps[i].StartTime); err == nil {
			add(start)
			if s := activityutil.FinitePtr(laps[i].TotalTimeSeconds); s != nil && *s >= 0 && *s <= math.MaxInt32 {
				add(start.Add(time.Duration(*s * float64(time.Second))))
			}
		}
		for _, track := range laps[i].Track {
			for _, point := range track.Points {
				if t, err := time.Parse(time.RFC3339Nano, point.Time); err == nil {
					add(t)
				}
			}
		}
	}
	first, last := activityutil.RecordingBounds(times)
	return timeBounds{first, last}
}

type tcxRecording struct {
	totalTime, totalDistance     float64
	totalHRWeighted, totalHRTime float64
	maxHR                        int
	maxSpeed                     float64
	totalPoints                  int
	streams                      []model.StreamPoint
	windows                      []activitytime.Source
}

func collectTCXLaps(data *model.ActivityData, laps []tcxLap) (tcxRecording, error) {
	var recording tcxRecording
	bounds := recordingBounds(laps)
	for index, lap := range laps {
		if err := recording.addLap(data, lap, index, len(laps), bounds); err != nil {
			return tcxRecording{}, err
		}
	}
	return recording, nil
}

func (r *tcxRecording) addLap(data *model.ActivityData, lap tcxLap, index, lapCount int, bounds timeBounds) error {
	const maxTrackpoints = 10_000_000
	timing := lap.timing()
	lap.DistanceMeters = activityutil.FiniteValue(lap.DistanceMeters)
	lap.MaximumSpeed = activityutil.FinitePtr(lap.MaximumSpeed)
	r.totalTime += timing.elapsed
	r.totalDistance += lap.DistanceMeters
	if !elevfilter.ValidImportDistance(lap.DistanceMeters) || !elevfilter.ValidImportDistance(r.totalDistance) {
		return fmt.Errorf("invalid TCX lap distance")
	}

	// Count trackpoints for limit check.
	for _, track := range lap.Track {
		r.totalPoints += len(track.Points)
	}
	if r.totalPoints > maxTrackpoints {
		return fmt.Errorf("TCX file exceeds %d trackpoint limit", maxTrackpoints)
	}

	if lap.AvgHR != nil && timing.elapsed > 0 {
		r.totalHRWeighted += float64(lap.AvgHR.Value) * timing.elapsed
		r.totalHRTime += timing.elapsed
	}
	if lap.MaxHR != nil && int(lap.MaxHR.Value) > r.maxHR {
		r.maxHR = int(lap.MaxHR.Value)
	}

	l := lap.record(index, timing)
	if lapCount == 1 && timing.moving != nil {
		data.ExportedMovingTimeS = new(int(math.Round(*timing.moving)))
	}
	if lap.MaximumSpeed != nil && *lap.MaximumSpeed > r.maxSpeed {
		r.maxSpeed = *lap.MaximumSpeed
	}
	offset := len(r.streams)
	for _, track := range lap.Track {
		var err error
		r.streams, err = track.appendStreams(r.streams)
		if err != nil {
			return err
		}
	}
	source := completeTCXLapWindow(data, &l, bounds, r.streams[offset:], timing.recorded)
	r.windows = append(r.windows, source)
	data.Laps = append(data.Laps, l)
	return nil
}

type tcxLapTiming struct {
	elapsed, timer float64
	recorded       *int
	moving         *float64
}

func (lap tcxLap) timing() tcxLapTiming {
	var timing tcxLapTiming
	// Non-finite durations count as absent; an explicit zero is still known.
	if v := activityutil.FinitePtr(lap.TotalTimeSeconds); v != nil && *v >= 0 && *v <= math.MaxInt32 {
		timing.elapsed = *v
		timing.recorded = new(int(math.Round(*v)))
	}
	timing.timer = timing.elapsed
	if lap.Extensions == nil || lap.Extensions.Timing == nil {
		return timing
	}
	// Generated summaries put wall time in the standard duration field.
	timing.recorded, timing.timer = nil, 0
	if v := activityutil.FinitePtr(lap.Extensions.Timing.Timer); v != nil && *v >= 0 && *v <= timing.elapsed {
		timing.recorded = new(int(math.Round(*v)))
		timing.timer = *v
	}
	if v := activityutil.FinitePtr(lap.Extensions.Timing.Moving); v != nil && *v >= 0 && *v <= timing.elapsed {
		timing.moving = v
	}
	return timing
}

func (lap tcxLap) record(index int, timing tcxLapTiming) model.LapRecord {
	lapStart, _ := time.Parse(time.RFC3339, lap.StartTime)
	l := model.LapRecord{
		MessageIndex:      index,
		ID:                uuid.New().String(),
		StartTime:         lapStart,
		TotalElapsedTimeS: timing.elapsed,
		TotalTimerTimeS:   timing.timer,
		HasTimer:          timing.recorded != nil,
		TotalDistanceM:    lap.DistanceMeters,
		TotalCalories:     int(lap.Calories),
	}
	if timing.moving != nil {
		l.TotalMovingTimeS = *timing.moving
	}
	if lap.AvgHR != nil {
		l.AvgHeartRate = int(lap.AvgHR.Value)
	}
	if lap.MaxHR != nil {
		l.MaxHeartRate = int(lap.MaxHR.Value)
	}
	if lap.AvgCadence != nil {
		l.AvgCadence = int(*lap.AvgCadence)
	}
	if lap.MaximumSpeed != nil {
		l.MaxSpeedMS = *lap.MaximumSpeed
	}
	if lap.Extensions != nil && lap.Extensions.LX != nil {
		lap.Extensions.LX.apply(&l)
	}
	return l
}

func (lx *tcxLX) apply(l *model.LapRecord) {
	if lx.AvgWatts != nil {
		l.AvgPowerW = int(*lx.AvgWatts)
	}
	if lx.MaxWatts != nil {
		l.MaxPowerW = int(*lx.MaxWatts)
	}
	if lx.AvgRunCad != nil {
		l.AvgCadence = int(*lx.AvgRunCad)
	}
	if lx.MaxRunCad != nil {
		l.MaxCadence = int(*lx.MaxRunCad)
	} else if lx.MaxBikeCad != nil {
		l.MaxCadence = int(*lx.MaxBikeCad)
	}
}

func completeTCXLapWindow(data *model.ActivityData, l *model.LapRecord, bounds timeBounds, streams []model.StreamPoint, recorded *int) activitytime.Source {
	// Track coverage belongs to this lap only. A later unsampled lap
	// still contributes its duration and any gap before its start.
	first, last := activityutil.StreamTimeBounds(bounds.within(streams))
	if !bounds.contains(l.StartTime) {
		l.StartTime = first
	}
	if l.StartTime.IsZero() || (!first.IsZero() && first.Before(l.StartTime)) {
		l.StartTime = first
	}
	if l.StartTime.IsZero() {
		l.StartTime = data.EndedAt
		if l.StartTime.IsZero() {
			l.StartTime = data.StartedAt
		}
	}
	if !l.StartTime.IsZero() {
		if data.StartedAt.IsZero() || l.StartTime.Before(data.StartedAt) {
			data.StartedAt = l.StartTime
		}
		l.EndTime = l.StartTime.Add(time.Duration(l.TotalElapsedTimeS * float64(time.Second)))
		if last.After(l.EndTime) {
			l.EndTime = last
		}
		if l.EndTime.After(data.EndedAt) {
			data.EndedAt = l.EndTime
		}
	}
	w := activitytime.Window{Start: l.StartTime, End: l.EndTime, Timer: recorded}
	if !w.Start.IsZero() {
		l.TotalElapsedTimeS = w.End.Sub(w.Start).Seconds()
	}
	lapSource := activitytime.Source{Window: w}
	if recorded != nil {
		lapSource.Exact = new(time.Duration(l.TotalTimerTimeS * float64(time.Second)))
	}
	return lapSource
}
