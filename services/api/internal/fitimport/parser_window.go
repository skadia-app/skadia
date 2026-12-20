package fitimport

import (
	"math"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// sessionEndTime uses the latest of the session timestamp, start + elapsed
// and start + timer (some exporters report too little elapsed time).
// Summary-first files write the session before the records with timestamp
// equal to start_time. The caller can supply a missing start_time.
func sessionEndTime(s *mesgdef.Session, start time.Time) time.Time {
	end := s.Timestamp
	if !start.IsZero() {
		for _, duration := range []uint32{s.TotalElapsedTime, s.TotalTimerTime} {
			if duration != basetype.Uint32Invalid {
				if byDuration := start.Add(time.Duration(duration) * time.Millisecond); byDuration.After(end) {
					end = byDuration
				}
			}
		}
	}
	return end
}

// timerStoppedAt returns the time of the last timer stop_all event when the
// timer was not started again afterwards, and the zero time otherwise. Records
// after it were written while the timer was stopped (e.g. recovery heart rate
// before the activity is saved).
func timerStoppedAt(events []model.EventRecord) time.Time {
	var stop, start time.Time
	for _, e := range events {
		if e.Event != int16(typedef.EventTimer) {
			continue
		}
		switch e.EventType {
		case int16(typedef.EventTypeStopAll):
			if e.Timestamp.After(stop) {
				stop = e.Timestamp
			}
		case int16(typedef.EventTypeStart):
			if e.Timestamp.After(start) {
				start = e.Timestamp
			}
		}
	}
	if stop.IsZero() || !start.Before(stop) {
		return time.Time{}
	}
	return stop
}

// resolveActivityWindow anchors the window to the later of the session
// timestamp, start + elapsed and start + timer. A summary-first file may
// have timestamp == start, and an early summary may predate the final
// records. Only extend over records reachable from the summary. In a merged
// file these records belong to all sessions, so defer extension until then.
func resolveActivityWindow(data *model.ActivityData, session *mesgdef.Session, merge, singleSession bool) {
	if data.StartedAt.IsZero() {
		data.StartedAt, _ = activityutil.StreamTimeBounds(data.Streams)
	}
	data.ElapsedTimeS = max(data.ElapsedTimeS, data.DeviceMovingTimeS)
	data.EndedAt = sessionEndTime(session, data.StartedAt)
	if merge {
		return
	}
	if singleSession {
		data.EndedAt = withoutIdleTail(data, session)
		finishActivityWindow(data, activitytime.Transitions(data.Events))
	} else if !data.StartedAt.IsZero() && data.EndedAt.After(data.StartedAt) {
		(activitytime.Window{Start: data.StartedAt, End: data.EndedAt, Timer: data.TimerTimeS}).Apply(data)
	}
}

// withoutIdleTail returns the end of a session that was saved long after the
// device stopped: the reported duration, or the final stop or last record if
// the device reported too little. The timestamp of the summary only marks the saving.
func withoutIdleTail(data *model.ActivityData, session *mesgdef.Session) time.Time {
	var elapsed uint32
	for _, reported := range []uint32{session.TotalElapsedTime, session.TotalTimerTime} {
		if reported != basetype.Uint32Invalid {
			elapsed = max(elapsed, reported)
		}
	}
	transitions := activitytime.Transitions(data.Events)
	stopped := timerStoppedAt(transitions)
	reported := session.TotalElapsedTime != basetype.Uint32Invalid && session.TotalElapsedTime != 0
	if data.StartedAt.IsZero() || !reported && stopped.IsZero() {
		return data.EndedAt
	}
	end := data.StartedAt.Add(time.Duration(elapsed) * time.Millisecond)
	if stop := firstFinalStop(transitions); stop.After(end) && !stop.After(data.EndedAt) {
		end = stop
	}
	for i := range data.Streams {
		at := data.Streams[i].Time
		if at.After(end) && !at.After(data.EndedAt) && (stopped.IsZero() || !at.After(stopped)) {
			end = at
		}
	}
	return end
}

// firstFinalStop returns when the timer stopped for good. Some devices repeat
// the stop when the activity is saved.
func firstFinalStop(transitions []model.EventRecord) time.Time {
	var stop time.Time
	for _, e := range transitions {
		if e.EventType == int16(typedef.EventTypeStart) {
			stop = time.Time{}
		} else if stop.IsZero() {
			stop = e.Timestamp
		}
	}
	return stop
}

// summaryRounding is how far records may run past the summary without
// belonging to a continuation: file times count whole seconds.
const summaryRounding = 2 * time.Second

func finishActivityWindow(data *model.ActivityData, transitions []model.EventRecord) {
	if data.StartedAt.IsZero() {
		return
	}
	if data.EndedAt.Before(data.StartedAt) {
		data.EndedAt = data.StartedAt
	}
	end := activityutil.ContiguousRecordingEnd(data.Streams, data.EndedAt, timerStoppedAt(transitions), data.DistanceM, transitions)
	w := activitytime.Window{Start: data.StartedAt, End: end, Timer: data.TimerTimeS}
	if end.Sub(data.EndedAt) > summaryRounding {
		// A continuation invalidates the scope of the summary. Movement may
		// still be measured over both bouts without inferring a device total.
		w.Timer = nil
		moving := activityutil.ExtendedMovingTime(data.Streams, data.SportType, data.SubType, w.Start, w.End)
		if moving > 0 {
			data.DeviceMovingTimeS = min(w.Elapsed(), moving)
		}
	}
	w.Apply(data)
}

func clipSessionEnd(data *model.ActivityData, end time.Time) {
	if end.IsZero() || !end.Before(data.EndedAt) || end.Before(data.StartedAt) {
		return
	}
	w := activitytime.Window{Start: data.StartedAt, End: data.EndedAt, Timer: data.TimerTimeS}
	w.Clip(w.Start, end, data.Events).Apply(data)
	data.ExportedMovingTimeS = nil
	data.DeviceMovingTimeS = min(data.DeviceMovingTimeS, data.ElapsedTimeS)
	if data.TimerTimeS != nil {
		data.DeviceMovingTimeS = *data.TimerTimeS
	}
	data.MovingTimeS = activityutil.DeviceBoundedMovingTime(data.Streams, data.SportType, data.SubType, data.DeviceMovingTimeS, data.ElapsedTimeS)
	activityutil.SetDeviceMovingTimeOrigin(data)
}

// applyRecordedMovingTime keeps the moving time stored in the session message.
// A recording exported by Skadia replays its own value. Without a timer the
// value remains a bound for movement, but it is no timer evidence.
func applyRecordedMovingTime(data *model.ActivityData, exported bool) {
	if data.TotalMovingTimeS == nil || *data.TotalMovingTimeS > float64(data.ElapsedTimeS) {
		return
	}
	moving := int(math.Round(*data.TotalMovingTimeS))
	if exported {
		data.ExportedMovingTimeS = new(moving)
	}
	if data.TimerTimeS == nil {
		data.DeviceMovingTimeS = moving
	}
}

func applyStreamMovingTime(data *model.ActivityData) {
	// Refine MovingTimeS using stream data when speed or GPS information is
	// available. The device's TotalTimerTime (already set above) is a valid
	// upper bound because the device itself excluded manual/auto-pause periods.
	// Our stream-based calculation may produce a lower value when the device
	// did not pause but the athlete was actually stopped (e.g. red lights,
	// waiting at a summit). We take the minimum of both to stay conservative.
	// Importers and the reprocess that replace the parsed sport recompute
	// this with the final tuple (activityutil.RecomputeMovingTimeForSport).
	data.MovingTimeS = activityutil.DeviceBoundedMovingTime(data.Streams, data.SportType, data.SubType, data.DeviceMovingTimeS, data.ElapsedTimeS)
	activityutil.SetDeviceMovingTimeOrigin(data)

	if data.ExportedMovingTimeS != nil {
		activityutil.RecomputeMovingTimeForSport(data, data.SportType, data.SubType)
	}
}
