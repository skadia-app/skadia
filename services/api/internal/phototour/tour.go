// Package phototour finds the tour a photo belongs to. It only decides: the
// database package loads the tours, the importer package the photo.
package phototour

import (
	"cmp"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// Activity is a stored activity as far as it says something about photos.
type Activity struct {
	ID        string
	Title     string // as displayed, can be empty
	Window    activitytime.Window
	TimeZone  string // as stored, which can be empty or unknown
	HasTrack  bool   // a track that is shown
	HasPhotos bool
	// PlaceUnknown says that the track does not tell where the user was: the
	// activity is virtual or took place indoors.
	PlaceUnknown bool
}

// Recording is an activity with its legs, if it is a multisport activity.
type Recording struct {
	Activity
	Legs []Activity
}

// parts returns the activities that have the track of the recording.
func (r Recording) parts() []Activity {
	if len(r.Legs) > 0 {
		return r.Legs
	}
	return []Activity{r.Activity}
}

func (r Recording) hasTrack() bool {
	return slices.ContainsFunc(r.parts(), func(a Activity) bool { return a.HasTrack })
}

// Tour is all shown recordings of one outing, such as the devices of a group.
type Tour struct {
	// Main is the recording that stands for the tour.
	Main Recording
	// Recordings has all of them, Main included.
	Recordings []Recording
	// Zone is the time zone of Main, or that of the account if it has none.
	// ZoneName is its name.
	Zone     *time.Location
	ZoneName string
}

// New returns the tour of the recordings, of which there has to be one. main is
// the ID of the one that stands for it. If that one is not among them, the most
// complete one does. accountZone is the name of the time zone of the account.
func New(main string, recordings []Recording, accountZone string) Tour {
	recordings = slices.Clone(recordings)
	slices.SortFunc(recordings, func(a, b Recording) int { return compareCompleteness(a.completeness(), b.completeness()) })
	lead := max(0, slices.IndexFunc(recordings, func(r Recording) bool { return r.ID == main }))
	tour := Tour{Main: recordings[lead], Recordings: recordings, ZoneName: recordings[lead].TimeZone}
	var err error
	if tour.Zone, err = timezone.LoadRecorded(tour.ZoneName); err != nil {
		tour.ZoneName, tour.Zone = timezone.Resolve(accountZone)
	}
	return tour
}

// Span is from the earliest start to the latest end of a recording.
func (t Tour) Span() (start, end time.Time) {
	start, end = t.Recordings[0].Window.Start, t.Recordings[0].Window.End
	for _, r := range t.Recordings[1:] {
		if r.Window.Start.Before(start) {
			start = r.Window.Start
		}
		if r.Window.End.After(end) {
			end = r.Window.End
		}
	}
	return start, end
}

// Gap is how far the time is from the closest recording, 0 during one.
func (t Tour) Gap(at time.Time) time.Duration {
	gap := gapTo(t.Recordings[0].Window, at)
	for _, r := range t.Recordings[1:] {
		gap = min(gap, gapTo(r.Window, at))
	}
	return gap
}

func gapTo(w activitytime.Window, at time.Time) time.Duration {
	return max(0, w.Start.Sub(at), at.Sub(w.End))
}

// ReadClock returns the instant at which a clock in the time zone of the tour
// showed the date and time. In an hour that clocks show twice, the instant
// closer to the tour counts, or else the earlier one.
func (t Tour) ReadClock(clock time.Time) time.Time {
	earlier, later := timezone.ClockTimes(clock, t.Zone)
	if t.Gap(later) < t.Gap(earlier) {
		return later.UTC()
	}
	return earlier.UTC()
}

// ActivityAt is the activity that gets a photo of the tour: the main recording
// or, in a multisport activity, the leg at that time or the closest one.
func (t Tour) ActivityAt(at time.Time) Activity {
	return slices.MinFunc(t.Main.parts(), func(a, b Activity) int {
		return cmp.Or(
			cmp.Compare(gapTo(a.Window, at), gapTo(b.Window, at)),
			a.Window.Start.Compare(b.Window.Start),
			cmp.Compare(a.ID, b.ID),
		)
	})
}

// TrackIDs returns the activities whose tracks tell where the user was.
func (t Tour) TrackIDs() []string {
	var ids []string
	for _, r := range t.Recordings {
		for _, part := range r.parts() {
			if !part.PlaceUnknown {
				ids = append(ids, part.ID)
			}
		}
	}
	return ids
}

func (t Tour) hasPhotos() bool {
	return slices.ContainsFunc(t.Recordings, func(r Recording) bool {
		return r.HasPhotos || slices.ContainsFunc(r.Legs, func(leg Activity) bool { return leg.HasPhotos })
	})
}

// nearlyEqual reports whether both tours share at least 90 percent of the
// longer one. A tour without a duration is not nearly equal to any.
func nearlyEqual(a, b Tour) bool {
	aStart, aEnd := a.Span()
	bStart, bEnd := b.Span()
	from, until := aStart, aEnd
	if bStart.After(from) {
		from = bStart
	}
	if bEnd.Before(until) {
		until = bEnd
	}
	longer := max(aEnd.Sub(aStart), bEnd.Sub(bStart))
	return aEnd.After(aStart) && bEnd.After(bStart) && until.Sub(from) >= longer-longer/10
}

// Range is a period of time with both of its ends.
type Range struct{ From, Until time.Time }

// NearlyEqualStarts returns when a tour can start that is nearly equal to t. It
// shares 90 percent of both, so it starts at most a tenth of its own length
// earlier and a tenth of the length of t later.
func (t Tour) NearlyEqualStarts() Range {
	start, end := t.Span()
	length := end.Sub(start)
	return Range{start.Add(-length/9 - time.Second), start.Add(length/10 + time.Second)}
}

// completeness orders recordings and tours: with a track before without one,
// then the longer one, the one that started earlier and the smaller ID.
type completeness struct {
	hasTrack bool
	length   time.Duration
	start    time.Time
	id       string
}

func (r Recording) completeness() completeness {
	return completeness{r.hasTrack(), r.Window.End.Sub(r.Window.Start), r.Window.Start, r.ID}
}

func (t Tour) completeness() completeness {
	start, end := t.Span()
	return completeness{slices.ContainsFunc(t.Recordings, Recording.hasTrack), end.Sub(start), start, t.Main.ID}
}

// compareCompleteness sorts the more complete one first.
func compareCompleteness(a, b completeness) int {
	if a.hasTrack != b.hasTrack {
		if a.hasTrack {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(b.length, a.length), a.start.Compare(b.start), cmp.Compare(a.id, b.id))
}
