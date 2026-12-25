package strava

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var planStart = time.Date(2033, 8, 13, 9, 0, 0, 0, time.UTC)

// planPoints records every second for an hour.
func planPoints() []model.StreamPoint {
	points := make([]model.StreamPoint, 3601)
	for i := range points {
		points[i].Time = planStart.Add(time.Duration(i) * time.Second)
	}
	return points
}

func recordingOf(points []model.StreamPoint) *model.ActivityData {
	return &model.ActivityData{Streams: points}
}

func planRow(from, to time.Duration) exportRow {
	return exportRow{id: 1, file: "a.gpx", start: planStart.Add(from), elapsed: to - from}
}

func TestPlanOfASingleRow(t *testing.T) {
	const s, m, h = time.Second, time.Minute, time.Hour
	for name, tc := range map[string]struct {
		from, to          time.Duration // of the row
		cutFrom, cutTo    time.Duration
		whole, notTrimmed bool
	}{
		"same":                        {from: 0, to: h, whole: true},
		"both ends just inside":       {from: 30 * s, to: h - 30*s, whole: true},
		"start over the limit":        {from: 31 * s, to: h, cutFrom: 31 * s, cutTo: h},
		"end over the limit":          {from: 0, to: h - 31*s, cutFrom: 0, cutTo: h - 31*s},
		"start cut, end rounded":      {from: 5 * m, to: h - 30*s, cutFrom: 5 * m, cutTo: h},
		"both cut":                    {from: 5 * m, to: 50 * m, cutFrom: 5 * m, cutTo: 50 * m},
		"wider on both sides":         {from: -10 * m, to: h + 10*m, whole: true},
		"wider by the limit, end cut": {from: -30 * s, to: 40 * m, cutFrom: 0, cutTo: 40 * m},
		"wider over the limit, cut":   {from: -31 * s, to: 40 * m, notTrimmed: true},
		"start cut, longer":           {from: 10 * m, to: h + 31*s, notTrimmed: true},
		"start cut, longer by limit":  {from: 10 * m, to: h + 30*s, cutFrom: 10 * m, cutTo: h},
		"before the recording":        {from: -40 * m, to: -10 * m, notTrimmed: true},
		"after the recording":         {from: 70 * m, to: 80 * m, notTrimmed: true},
		"time zone ahead":             {from: 2 * h, to: 3 * h, whole: true},
		"time zone behind":            {from: -45 * m, to: 15 * m, whole: true},
		"time zone, limits":           {from: 15*m + 30*s, to: 75*m + 25*s, whole: true},
		"time zone, start off":        {from: 15*m + 31*s, to: 75*m + 31*s, notTrimmed: true},
		"time zone, length off":       {from: 15 * m, to: 75*m + 6*s, notTrimmed: true},
		"no length":                   {from: 30 * s, to: 30 * s, whole: true},
		"no length, later start":      {from: 31 * s, to: 31 * s, notTrimmed: true},
		"no length, earlier start":    {from: -h, to: -h, whole: true},
		"two points":                  {from: 10 * m, to: 10*m + s, cutFrom: 10 * m, cutTo: 10*m + s},
	} {
		t.Run(name, func(t *testing.T) {
			row := planRow(tc.from, tc.to)
			plan := planRecording(row, []exportRow{row}, recordingOf(planPoints()))
			if (plan.review == importutil.ReviewNotTrimmed) != tc.notTrimmed || plan.partial == tc.whole {
				t.Fatalf("plan = %+v", plan)
			}
			if (plan.trim == nil) != (tc.whole || tc.notTrimmed) {
				t.Fatalf("trim = %+v", plan.trim)
			}
			if plan.trim == nil {
				return
			}
			if want := (shownRange{planStart.Add(tc.cutFrom), planStart.Add(tc.cutTo)}); *plan.trim != want {
				t.Errorf("trim = %v, want %v", *plan.trim, want)
			}
		})
	}
}

// A row counts whole seconds, and the editor picks points.
func TestTrimsAtRecordedPoints(t *testing.T) {
	var points []model.StreamPoint
	for i := range 100 {
		points = append(points, model.StreamPoint{Time: planStart.Add(time.Duration(i)*10*time.Second + 500*time.Millisecond)})
	}
	row := planRow(100*time.Second, 300*time.Second)
	plan := planRecording(row, []exportRow{row}, recordingOf(points))
	if plan.trim == nil || *plan.trim != (shownRange{points[10].Time, points[30].Time}) {
		t.Fatalf("trim = %+v", plan.trim)
	}
	// Both ends lie between two points.
	row = planRow(101*time.Second, 109*time.Second)
	if plan := planRecording(row, []exportRow{row}, recordingOf(points)); plan.review != importutil.ReviewNotTrimmed {
		t.Errorf("a part without points: %+v", plan)
	}
	twice := slices.Insert(slices.Clone(points), 10, points[10])
	row = planRow(95*time.Second, 105*time.Second)
	if plan := planRecording(row, []exportRow{row}, recordingOf(twice)); plan.review != importutil.ReviewNotTrimmed {
		t.Errorf("a part of one moment: %+v", plan)
	}
	if plan := planRecording(row, []exportRow{row}, recordingOf(points[:1])); plan != (recordingPlan{}) {
		t.Errorf("a recording without a course: %+v", plan)
	}
}

// A point from before the clock was set is no start of the recording.
func TestPlanIgnoresPointsWithAWrongClock(t *testing.T) {
	early, late := planStart.AddDate(-33, 0, 0), planStart.AddDate(0, 0, 3)
	points := append([]model.StreamPoint{{Time: early}}, append(planPoints(), model.StreamPoint{Time: late})...)
	whole := planRow(0, time.Hour)
	if plan := planRecording(whole, []exportRow{whole}, recordingOf(points)); plan != (recordingPlan{}) {
		t.Errorf("whole recording: %+v", plan)
	}
	cut := planRow(10*time.Minute, time.Hour)
	if plan := planRecording(cut, []exportRow{cut}, recordingOf(points)); plan.trim == nil || *plan.trim != (shownRange{cut.start, cut.end()}) {
		t.Errorf("trimmed recording: %+v", plan)
	}
	if from, to := recordedRange([]*model.ActivityData{{StartedAt: early, EndedAt: late, Streams: points}}); !from.Equal(whole.start) || !to.Equal(whole.end()) {
		t.Errorf("recorded from %v to %v", from, to)
	}
}

func TestPlanOfSeveralRows(t *testing.T) {
	const s, m, h = time.Second, time.Minute, time.Hour
	without := func(change func(*exportRow)) exportRow {
		row := planRow(30*m, h)
		change(&row)
		return row
	}
	for name, tc := range map[string]struct {
		rows    []exportRow
		divides bool
	}{
		"consecutive":        {[]exportRow{planRow(0, 30*m), planRow(30*m, h)}, true},
		"gap":                {[]exportRow{planRow(0, 20*m), planRow(30*m, h)}, true},
		"overlap by 1 s":     {[]exportRow{planRow(0, 30*m+s), planRow(30*m, h)}, true},
		"overlap by 2 s":     {[]exportRow{planRow(0, 30*m+2*s), planRow(30*m, h)}, false},
		"edges at the limit": {[]exportRow{planRow(-30*s, 30*m), planRow(30*m, h+30*s)}, true},
		"start outside":      {[]exportRow{planRow(-31*s, 30*m), planRow(30*m, h)}, false},
		"end outside":        {[]exportRow{planRow(0, 30*m), planRow(30*m, h+31*s)}, false},
		"same activity":      {[]exportRow{planRow(0, h), planRow(0, h)}, false},
		"no length":          {[]exportRow{planRow(0, 30*m), without(func(r *exportRow) { r.elapsed = 0 })}, false},
		"no start":           {[]exportRow{planRow(0, 30*m), without(func(r *exportRow) { r.start = time.Time{} })}, false},
		"no ID":              {[]exportRow{planRow(0, 30*m), without(func(r *exportRow) { r.id = 0 })}, false},
		"one point":          {[]exportRow{planRow(0, 30*m), planRow(h, h+s)}, false},
		"three":              {[]exportRow{planRow(0, 10*m), planRow(10*m, 20*m), planRow(25*m, 40*m)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			for i, row := range tc.rows {
				plan := planRecording(row, tc.rows, recordingOf(planPoints()))
				if plan.trim != nil {
					t.Errorf("row %d trims the recording of another one", i+1)
				}
				if (plan.review == importutil.ReviewSameRecording) == tc.divides {
					t.Errorf("row %d: review %q", i+1, plan.review)
				}
				if whole := name == "same activity"; plan.partial == whole {
					t.Errorf("row %d: totals of a part = %v", i+1, plan.partial)
				}
			}
		})
	}
}

// The recording is split where the next activity begins. A part is only trimmed
// if the row leaves out more than rounding explains, or a break.
func TestDivideARecording(t *testing.T) {
	const s, m, h = time.Second, time.Minute, time.Hour
	type part struct{ cutFrom, cutTo, trimFrom, trimTo time.Duration } // -1 for none
	const none = time.Duration(-1)
	// paused stops at 20 minutes and continues at 40.
	paused := slices.DeleteFunc(planPoints(), func(p model.StreamPoint) bool {
		at := p.Time.Sub(planStart)
		return at > 20*m && at < 40*m
	})
	stopped := recordingOf(planPoints())
	stopped.StartedAt, stopped.EndedAt = planStart, planStart.Add(50*m)
	for name, tc := range map[string]struct {
		recording *model.ActivityData
		rows      []exportRow
		want      []part
	}{
		"consecutive": {recordingOf(planPoints()), []exportRow{planRow(0, 30*m), planRow(30*m, h)}, []part{{none, 30 * m, none, none}, {30 * m, none, none, none}}},
		"limits": {recordingOf(planPoints()), []exportRow{planRow(30*s, 30*m-30*s), planRow(30*m, h-30*s)},
			[]part{{none, 30 * m, none, none}, {30 * m, none, none, none}}},
		"over the limits": {recordingOf(planPoints()), []exportRow{planRow(31*s, 30*m-31*s), planRow(30*m, h-31*s)},
			[]part{{none, 30 * m, 31 * s, 30*m - 31*s}, {30 * m, none, 30 * m, h - 31*s}}},
		"overlap": {recordingOf(planPoints()), []exportRow{planRow(0, 30*m+s), planRow(30*m, h)}, []part{{none, 30 * m, none, none}, {30 * m, none, none, none}}},
		"three with a gap": {recordingOf(planPoints()), []exportRow{planRow(0, 10*m), planRow(10*m, 20*m), planRow(25*m, h)},
			[]part{{none, 10 * m, none, none}, {10 * m, 25 * m, 10 * m, 20 * m}, {25 * m, none, none, none}}},
		"break without points": {recordingOf(paused), []exportRow{planRow(0, 20*m), planRow(40*m, h)}, []part{{none, 40 * m, 0, 20 * m}, {40 * m, none, none, none}}},
		"break counted":        {recordingOf(paused), []exportRow{planRow(0, 40*m), planRow(40*m, h)}, []part{{none, 40 * m, none, none}, {40 * m, none, none, none}}},
		"until the stop":       {stopped, []exportRow{planRow(0, 30*m), planRow(30*m, 50*m)}, []part{{none, 30 * m, none, none}, {30 * m, none, none, none}}},
		"after the stop":       {stopped, []exportRow{planRow(0, 50*m), planRow(51*m, h)}, nil},
		"one moment left":      {recordingOf(planPoints()), []exportRow{planRow(0, s), planRow(0, h)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			at := func(p *time.Time) time.Duration {
				if p == nil {
					return none
				}
				return p.Sub(planStart)
			}
			var got []part
			for _, p := range divide(tc.rows, tc.recording) {
				g := part{at(p.cut.From), at(p.cut.To), none, none}
				if trim := p.plan.trim; trim != nil {
					g.trimFrom, g.trimTo = at(&trim.from), at(&trim.to)
				}
				if !p.plan.partial || p.plan.review != "" {
					t.Errorf("plan = %+v", p.plan)
				}
				got = append(got, g)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("parts = %v, want %v", got, tc.want)
			}
		})
	}
}
