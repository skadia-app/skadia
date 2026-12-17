package fitimport

import (
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// sessionEndTime returns the end of a FIT session: the later of its timestamp
// and start + total_elapsed_time. Summary-first files write the session before
// the records with timestamp == start_time, so the timestamp alone is not the
// end. start is passed separately so callers can supply a fallback start for
// sessions without start_time. Returns the zero time when neither is usable.
func sessionEndTime(s *mesgdef.Session, start time.Time) time.Time {
	end := s.Timestamp
	if !start.IsZero() && s.TotalElapsedTime != basetype.Uint32Invalid {
		if byElapsed := start.Add(time.Duration(s.TotalElapsedTime) * time.Millisecond); byElapsed.After(end) {
			end = byElapsed
		}
	}
	return end
}

// streamTimeBounds returns the earliest and latest stream timestamps, ignoring
// points without a timestamp.
func streamTimeBounds(streams []model.StreamPoint) (first, last time.Time) {
	for i := range streams {
		ts := streams[i].Time
		if ts.IsZero() {
			continue
		}
		if first.IsZero() || ts.Before(first) {
			first = ts
		}
		if ts.After(last) {
			last = ts
		}
	}
	return first, last
}

// latestTimeAtOrBefore returns the latest stream timestamp not after limit.
func latestTimeAtOrBefore(streams []model.StreamPoint, limit time.Time) time.Time {
	var latest time.Time
	for i := range streams {
		if ts := streams[i].Time; !ts.After(limit) && ts.After(latest) {
			latest = ts
		}
	}
	return latest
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
	if stop.IsZero() || start.After(stop) {
		return time.Time{}
	}
	return stop
}

// extendWindowEnd returns the window end for an activity starting at
// data.StartedAt: at least end and start + elapsed time, extended over the
// records contiguous with it (record gaps up to the recording-gap threshold,
// or longer pauses after which the cumulative distance continues below
// data.DistanceM, the summed session distance), but not past stopAt when the
// timer was stopped. Isolated far-future records and clock jumps beyond the
// pause bound do not move the end (see activityutil.ContiguousRecordingEnd).
func extendWindowEnd(data *model.ActivityData, end, stopAt time.Time) time.Time {
	start := data.StartedAt
	if !start.IsZero() {
		if byElapsed := start.Add(time.Duration(data.ElapsedTimeS) * time.Second); byElapsed.After(end) {
			end = byElapsed
		}
	}
	if end.IsZero() {
		end = start
	}
	return activityutil.ContiguousRecordingEnd(data.Streams, end, stopAt, data.DistanceM)
}

// resolveActivityWindow derives StartedAt, EndedAt and ElapsedTimeS from the
// session summary and the records, since the summary alone is not reliable:
//   - summary-first files store session.timestamp == start_time;
//   - some files have no session timestamp at all;
//   - some exporters close the session seconds after the start while the
//     timer and the records run on for the whole recording.
//
// Elapsed time keeps the session value unless the session is evidently short
// or lacks it: it is raised to the timer time (FIT defines timer time <=
// elapsed time) and, for single-session files, to the span of the records up
// to the session end or contiguous with it. All records are stored as the
// activity's streams, so records written right after the session end are part
// of the recording, including records after a longer pause when the
// cumulative distance continues and the session total distance
// (data.DistanceM) is not yet reached (see
// activityutil.ContiguousRecordingEnd for the guards). Records separated from
// it by more than the recording-gap threshold otherwise (a single far-future
// timestamp, a clock jump beyond the pause bound) and records after the timer
// was stopped (stopAt) are not. With several sessions (same-sport
// files merged into one activity) the records belong to all sessions and
// mergeSessionTotals sums the per-session totals and extends the window, so
// the records must not be applied to the first session here.
//
// The window is start .. max(session timestamp, start + elapsed time,
// contiguous records). It never ends earlier than the session timestamp, so
// regular files keep their end time. Elapsed time is not stretched to the
// session timestamp: a file saved some time after the timer stopped carries a
// later timestamp than start + total_elapsed_time without a longer recording.
func resolveActivityWindow(data *model.ActivityData, session *mesgdef.Session, singleSession bool, stopAt time.Time) {
	first, _ := streamTimeBounds(data.Streams)

	start := session.StartTime
	if start.IsZero() {
		start = first
	}
	data.StartedAt = start

	if data.MovingTimeS > data.ElapsedTimeS {
		data.ElapsedTimeS = data.MovingTimeS
	}

	end := sessionEndTime(session, start)
	if singleSession {
		anchor := end
		if anchor.IsZero() {
			anchor = start
		}
		if byElapsed := start.Add(time.Duration(data.ElapsedTimeS) * time.Second); !start.IsZero() && byElapsed.After(anchor) {
			anchor = byElapsed
		}
		lastRecord := latestTimeAtOrBefore(data.Streams, anchor)
		if recordEnd := activityutil.ContiguousRecordingEnd(data.Streams, anchor, stopAt, data.DistanceM); recordEnd.After(anchor) {
			end = recordEnd
			lastRecord = recordEnd
		}
		if span := int(lastRecord.Sub(start).Seconds()); !start.IsZero() && lastRecord.After(start) && span > data.ElapsedTimeS {
			data.ElapsedTimeS = span
		}
	}
	if !start.IsZero() {
		if byElapsed := start.Add(time.Duration(data.ElapsedTimeS) * time.Second); byElapsed.After(end) {
			end = byElapsed
		}
	}
	if !end.IsZero() && end.Before(start) {
		end = start
	}
	data.EndedAt = end
}

func refineElapsedTimeFromStreams(data *model.ActivityData) {
	// For merged files (multi-source GPX exports and FIT-stitching tools) the session's TotalElapsedTime can be
	// the span from first to last timestamp (e.g. 17h) rather than actual recording
	// time (e.g. 1h28). Cap ElapsedTimeS to the recording time if significantly lower.
	// The device timer bounds the cap from below: timer time <= elapsed time, and
	// record gaps while the timer runs (sensor dropout) are part of the activity.
	// A stitched file's timer excludes the stitched gap, so the cap still applies there.
	if len(data.Streams) >= 2 {
		recordingTime := activityutil.CalcRecordingTime(data.Streams)
		if capped := max(recordingTime, data.MovingTimeS); recordingTime > 0 && capped < data.ElapsedTimeS {
			data.ElapsedTimeS = capped
		}
	}
}

func applyStreamMovingTime(data *model.ActivityData) {
	// Refine MovingTimeS using stream data when speed or GPS information is
	// available. The device's TotalTimerTime (already set above) is a valid
	// upper bound because the device itself excluded manual/auto-pause periods.
	// Our stream-based calculation may produce a lower value when the device
	// did not pause but the athlete was actually stopped (e.g. red lights,
	// waiting at a summit). We take the minimum of both to stay conservative.
	// Moving time cannot exceed elapsed time; the timer raise and the bounded
	// recording-time cap above already ensure it, the helper guards it.
	// Importers and the reprocess that replace the parsed sport recompute
	// this with the final tuple (activityutil.RecomputeMovingTimeForSport).
	data.MovingTimeS = activityutil.DeviceBoundedMovingTime(data.Streams, data.SportType, data.SubType, data.DeviceMovingTimeS, data.ElapsedTimeS)
	activityutil.SetDeviceMovingTimeOrigin(data)
}
