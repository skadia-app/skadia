package garminconnect

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
)

const (
	startTolerance    = database.RecordingStartTolerance
	durationTolerance = database.RecordingDurationTolerance
)

type state int

const (
	present state = iota
	skipped
	missing
	failed
)

// compared is what Garmin's list means for an account.
type compared struct {
	// states are those of the entries of the list, in its order.
	states []state
	// linked are entries whose activity only the times show.
	linked map[int64]string
	// deleted are skipped entries for which this is not stored yet.
	deleted []int64
	// settled are entries that failed before and are neither missing nor failed
	// any more, in no order.
	settled []int64
}

// compare decides about every entry of the list. The first rule that applies
// counts:
//
//  1. An activity is linked to the entry, or has its ID: present. Without a link
//     not if the import of its file was interrupted, which another import
//     finishes. That links the entry, also if the activity waits for another
//     file.
//  2. The times fit exactly one activity, and that one exactly one entry:
//     present, and linked from now on.
//  3. An attempt to import it failed, and the next one is not yet due: failed.
//  4. The ID is remembered as deleted: skipped. Choosing an entry removes its
//     ID, so this deletion is the later decision.
//  5. The account wants the entry although it was deleted or left out, and no
//     recording with its times was deleted since then: missing.
//  6. The times fit remembered deletions, at least as many as there are entries
//     for them: skipped, and the ID is remembered from now on.
//  7. Everything else is missing.
func compare(list []garminapi.Activity, known *database.GarminKnown, now time.Time) compared {
	at := newTimelines(list, known)
	hasID, exists := map[int64]bool{}, map[string]bool{}
	for _, r := range known.Recordings {
		exists[r.ActivityID] = true
		if !r.Unfinished {
			hasID[r.GarminID] = true
		}
	}
	result := compared{states: make([]state, len(list)), linked: map[int64]string{}}
	for i, a := range list {
		id := *a.ActivityID
		if hasID[id] || exists[known.Linked[id]] {
			continue
		}
		if recording, ok := at.recordingOf(a); ok {
			result.linked[id] = known.Recordings[recording].ActivityID
			continue
		}
		next, tried := known.Failed[id]
		switch {
		case tried && (next.IsZero() || next.After(now)):
			result.states[i] = failed
		case known.Deleted[id]:
			result.states[i] = skipped
			if _, wanted := known.Wanted[id]; wanted {
				result.deleted = append(result.deleted, id)
			}
		case at.wanted(a, known):
			result.states[i] = missing
		case at.deleted(a):
			result.states[i] = skipped
			result.deleted = append(result.deleted, id)
		default:
			result.states[i] = missing
		}
	}
	open := map[int64]bool{}
	for i, a := range list {
		open[*a.ActivityID] = result.states[i] == missing || result.states[i] == failed
	}
	for id := range known.Failed {
		if !open[id] {
			result.settled = append(result.settled, id)
		}
	}
	return result
}

// timelines are the times of Garmin's entries, of the finished recordings and
// of the remembered deletions.
type timelines struct{ entries, recordings, deletions timeline }

func newTimelines(list []garminapi.Activity, known *database.GarminKnown) timelines {
	var at timelines
	for i, a := range list {
		if start, elapsed, ok := times(a); ok {
			at.entries = append(at.entries, span{start, elapsed, i})
		}
	}
	for i, r := range known.Recordings {
		if !r.Unfinished && !r.Start.IsZero() {
			at.recordings = append(at.recordings, span{r.Start, r.End.Sub(r.Start), i})
		}
	}
	for i, d := range known.DeletedTimes {
		at.deletions = append(at.deletions, span{d.Start, d.End.Sub(d.Start), i})
	}
	at.entries.sort()
	at.recordings.sort()
	at.deletions.sort()
	return at
}

// recordingOf returns the index of the only recording with the times of an
// entry, if no other entry has them.
func (t timelines) recordingOf(a garminapi.Activity) (index int, ok bool) {
	start, elapsed, ok := times(a)
	if !ok {
		return 0, false
	}
	fit := t.recordings.near(start, elapsed)
	if len(fit) != 1 || len(t.entries.near(fit[0].start, fit[0].duration)) != 1 {
		return 0, false
	}
	return fit[0].index, true
}

// wanted reports whether the account chose the entry and did not delete its
// recording after that.
func (t timelines) wanted(a garminapi.Activity, known *database.GarminKnown) bool {
	since, ok := known.Wanted[*a.ActivityID]
	if !ok {
		return false
	}
	start, elapsed, timed := times(a)
	return !timed || !slices.ContainsFunc(t.deletions.near(start, elapsed), func(d span) bool {
		return known.DeletedTimes[d.index].DeletedAt.After(since)
	})
}

// deleted reports whether the times of an entry are those of deletions, which
// have to be as many as the entries that they could stand for.
func (t timelines) deleted(a garminapi.Activity) bool {
	start, elapsed, ok := times(a)
	if !ok {
		return false
	}
	near, meant := t.deletions.near(start, elapsed), map[int]bool{}
	for _, deletion := range near {
		for _, entry := range t.entries.near(deletion.start, deletion.duration) {
			meant[entry.index] = true
		}
	}
	return len(near) > 0 && len(near) >= len(meant)
}

// times returns when the recording of an entry began and how long it took with
// breaks, and false if Garmin does not say.
func times(a garminapi.Activity) (start time.Time, elapsed time.Duration, ok bool) {
	start, err := time.Parse(time.DateTime, a.StartTimeGMT)
	if err != nil || a.ElapsedDuration == nil {
		return time.Time{}, 0, false
	}
	return start, time.Duration(*a.ElapsedDuration * float64(time.Second)), true
}

type span struct {
	start    time.Time
	duration time.Duration
	index    int
}

// timeline is sorted by start.
type timeline []span

func (t timeline) sort() {
	slices.SortFunc(t, func(a, b span) int { return a.start.Compare(b.start) })
}

// near returns what began at the same time and took as long.
func (t timeline) near(start time.Time, duration time.Duration) (fit []span) {
	first, _ := slices.BinarySearchFunc(t, start.Add(-startTolerance), func(s span, at time.Time) int { return s.start.Compare(at) })
	for _, s := range t[first:] {
		if s.start.Sub(start) > startTolerance {
			break
		}
		if (s.duration - duration).Abs() <= durationTolerance {
			fit = append(fit, s)
		}
	}
	return fit
}
