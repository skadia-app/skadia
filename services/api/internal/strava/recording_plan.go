package strava

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// clockStep is the step in which time zones differ. An activity of the same
	// length whose start is off by a multiple of it was not cut, one side only
	// took the local time for UTC.
	clockStep = 15 * time.Minute
	// lengthTolerance is how far the length of such an activity can be off.
	lengthTolerance = 5 * time.Second
	// maxOverlap of two consecutive activities comes from rounding.
	maxOverlap = time.Second
)

// recordingPlan tells how to import a row with the recording it names.
type recordingPlan struct {
	trim    *shownRange // the part a new activity shows, nil for all of it
	partial bool        // the totals of the row are not those of the recording
	review  string      // what the account has to check if the recording is new
}

// planRecording compares the row with the recorded points. shared are all rows
// of the recording, by start.
func planRecording(row exportRow, shared []exportRow, recording *model.ActivityData) recordingPlan {
	shown := row.shows(recording)
	switch {
	case len(shared) > 1:
		plan := recordingPlan{partial: !shown.whole}
		if !divides(shared, recording.Streams) {
			plan.review = importutil.ReviewSameRecording
		}
		return plan
	case shown.whole:
		return recordingPlan{}
	case shown.trim == nil:
		return recordingPlan{partial: true, review: importutil.ReviewNotTrimmed}
	default:
		return recordingPlan{trim: shown.trim, partial: true}
	}
}

// tell names the activities to check after row has created the recording, and
// returns what the import history says about it.
func (p recordingPlan) tell(ctx context.Context, params ImportParams, result *ImportResult, row exportRow, shared []exportRow) error {
	switch p.review {
	case importutil.ReviewNotTrimmed:
		importutil.AddReview(&result.Review, p.review, row.label(ctx, params, "")())
		return importdiag.ErrNotTrimmed
	case importutil.ReviewSameRecording:
		for _, other := range shared {
			if other.index != row.index {
				importutil.AddReview(&result.Review, p.review, other.label(ctx, params, "")())
			}
		}
	}
	return nil
}

// shownPart is the part of a recording that an activity of the export shows.
type shownPart struct {
	whole bool
	trim  *shownRange // nil if the whole recording shows or the part is not known
}

// shownRange lies between two recorded points.
type shownRange struct{ from, to time.Time }

func (r shownRange) window() *editor.Window { return &editor.Window{From: &r.from, To: &r.to} }

// shows compares the times of the row with the recorded points. The times in
// the header of a file are no measure: a device can write its first point long
// after the start. The part begins and ends at a point, as if the user had
// picked it in the editor, and only leaves out points beyond a side that differs.
//
// An untrimmed activity does not show points the device wrote after it was
// stopped, so they are no sign of a cut either.
func (r exportRow) shows(recording *model.ActivityData) shownPart {
	points := editor.Window{}.Within(editor.ParsedTiming(recording).Window).Filter(recording.Streams)
	first, last := activityutil.RecordingBounds(points)
	if !first.Before(last) {
		return shownPart{whole: true} // nothing to cut
	}
	startsLate := r.start.Sub(first) > edgeTolerance
	if r.elapsed == 0 {
		return shownPart{whole: !startsLate}
	}
	endsEarly := last.Sub(r.end()) > edgeTolerance
	if !startsLate && !endsEarly || r.shifted(first, last) {
		return shownPart{whole: true}
	}
	if !r.within(activityutil.RecordingBounds(recording.Streams)) {
		return shownPart{}
	}
	from, to := first, last
	if startsLate {
		from = r.start
	}
	if endsEarly {
		to = r.end().Add(time.Second - 1) // the row counts whole seconds
	}
	inside := model.StreamPointsBetween(points, &from, &to)
	if from, to = activityutil.RecordingBounds(inside); !from.Before(to) {
		return shownPart{}
	}
	return shownPart{trim: &shownRange{from, to}}
}

// shifted reports whether the row differs from the recording only by a time zone.
func (r exportRow) shifted(first, last time.Time) bool {
	shift := r.start.Sub(first)
	return (r.elapsed-last.Sub(first)).Abs() <= lengthTolerance && (shift-shift.Round(clockStep)).Abs() <= edgeTolerance
}

func (r exportRow) within(first, last time.Time) bool {
	return first.Sub(r.start) <= edgeTolerance && r.end().Sub(last) <= edgeTolerance
}

// divides reports whether the rows, by start, are consecutive parts of the
// recording, so that it could be split into them.
func divides(rows []exportRow, points []model.StreamPoint) bool {
	first, last := activityutil.RecordingBounds(points)
	for i, r := range rows {
		if r.id == 0 || r.start.IsZero() || r.elapsed == 0 || !r.within(first, last) ||
			i > 0 && rows[i-1].end().Sub(r.start) > maxOverlap ||
			len(model.StreamPointsBetween(points, &r.start, new(r.end()))) < 2 {
			return false
		}
	}
	return true
}

// ofRecording returns the data of a row whose period is not that of the
// recording. The totals of the row describe the listed period, so the recording
// takes its own. A trimmed activity can still use them for trim, which is that
// period.
func ofRecording(row, recording *model.ActivityData, trim *shownRange) *model.ActivityData {
	return &model.ActivityData{
		Source: row.Source, StartedAt: row.StartedAt, Title: row.Title, Description: row.Description,
		SportType: row.SportType, SubType: row.SubType, Reported: reportedDuring(row, trim),
		IsElectric: row.IsElectric, IsVirtual: row.IsVirtual, IsIndoor: row.IsIndoor, IsCommute: row.IsCommute,

		// mergeActivityData adds the rest.
		ElevationLossM: recording.ElevationLossM, MaxElevationM: recording.MaxElevationM, MinElevationM: recording.MinElevationM,
		AvgSpeedMS: recording.AvgSpeedMS, MaxSpeedMS: recording.MaxSpeedMS,
		AvgCadence: recording.AvgCadence, AvgTemperatureC: recording.AvgTemperatureC,
		TotalCalories: recording.TotalCalories, TSS: recording.TSS,
	}
}

// reportedDuring returns the values a row lists. If the activity is trimmed,
// they are those of the trim, although the row rounds its times.
func reportedDuring(row *model.ActivityData, trim *shownRange) *model.ReportedValues {
	reported := *row.Reported
	if trim != nil {
		reported.StartedAt, reported.ElapsedTimeS = trim.from, int(trim.to.Sub(trim.from).Seconds())
	}
	return &reported
}
