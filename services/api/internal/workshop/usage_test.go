package workshop

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"
)

func usageAt(hour int) time.Time {
	return time.Date(2026, 1, 1, hour, 0, 0, 1, time.UTC)
}

func usageRow(id, gear string, hour int, metres float64) Assignment {
	return Assignment{ActivityID: id, GearID: gear, StartedAt: usageAt(hour), DistanceM: &metres}
}

func TestResolveUsageStorageAndTransfers(t *testing.T) {
	rows := []Assignment{
		usageRow("return", "a", 4, 10000), usageRow("away", "b", 3, 20000),
		usageRow("storage", "a", 2, 40000), usageRow("first", "a", 1, 30000),
	}
	for i, climb := range []float64{150, 350, 900, 600} {
		rows[i].ElevationGainM = &climb
	}
	spans := []Span{
		{"a", "a", "rear", usageAt(4), time.Time{}},
		{"a", "a", "front", usageAt(1), usageAt(2)},
		{"a", "b", "front", usageAt(3), usageAt(4)},
	}
	got, err := ResolveUsage(rows, spans)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	var distance, gain float64
	for _, u := range got {
		if u.Target == (Target{"part", "a"}) {
			parts = append(parts, u.ActivityID+"/"+u.GearID+"/"+u.Position)
			distance += u.Reading(DistanceM).Value
			gain += u.Reading(ElevationGainM).Value
		}
	}
	if len(got) != 7 || distance != 60000 || gain != 1100 ||
		!slices.Equal(parts, []string{"first/a/front", "away/b/front", "return/a/rear"}) {
		t.Fatalf("uses=%d parts=%v distance=%v gain=%v", len(got), parts, distance, gain)
	}
	slices.Reverse(rows)
	slices.Reverse(spans)
	if again, err := ResolveUsage(rows, spans); err != nil || !reflect.DeepEqual(got, again) {
		t.Fatalf("order affected replay: %v, %v", again, err)
	}
}

func TestResolveUsageRolesAndLifts(t *testing.T) {
	row := usageRow("trip", "skis", 1, 10000)
	row.MovingTimeS, row.ElapsedTimeS = new(int64(800)), new(int64(900))
	row.ElevationGainM, row.ElevationLossM = new(700.), new(500.)
	row.LiftDistanceM, row.LiftAscentM, row.LiftDescentM = new(2000.), new(100.), new(600.)
	override, other := row, row
	override.DistanceMOverride, override.MovingTimeSOverride = new(7000.), new(int64(750))
	other.DistanceMOverride = new(0.)
	raw := row
	raw.ActivityID, raw.ExcludeLiftSubtraction = "raw", true
	secondary := row
	secondary.ActivityID, secondary.IsGroupSecondary = "secondary", true
	missing := usageRow("unknown", "skis", 1, 0)
	missing.DistanceM = nil
	for _, tc := range []struct {
		name                                string
		rows                                []Assignment
		distance, moving, elapsed, up, down Reading
	}{
		{"net", []Assignment{row, row, secondary}, Reading{8000, Net}, Reading{800, Recorded}, Reading{900, Recorded}, Reading{600, Net}, Reading{0, Net}},
		{"raw", []Assignment{raw}, Reading{10000, Recorded}, Reading{800, Recorded}, Reading{900, Recorded}, Reading{700, Recorded}, Reading{500, Recorded}},
		{"override", []Assignment{row, override, override}, Reading{7000, Override}, Reading{750, Override}, Reading{900, Recorded}, Reading{600, Net}, Reading{0, Net}},
		{"zero", []Assignment{other, row}, Reading{0, Override}, Reading{800, Recorded}, Reading{900, Recorded}, Reading{600, Net}, Reading{0, Net}},
		{"conflict", []Assignment{override, other, override, row}, Reading{0, Conflicting}, Reading{750, Override}, Reading{900, Recorded}, Reading{600, Net}, Reading{0, Net}},
		{"missing", []Assignment{missing}, Reading{}, Reading{}, Reading{}, Reading{}, Reading{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveUsage(tc.rows, []Span{{PartID: "skin", GearID: "skis", Start: usageAt(0)}})
			if err != nil || len(got) != 2 {
				t.Fatalf("uses=%v err=%v", got, err)
			}
			for _, u := range got {
				for metric, want := range map[Metric]Reading{
					DistanceM: tc.distance, MovingTimeS: tc.moving, ElapsedTimeS: tc.elapsed, ElevationGainM: tc.up, ElevationLossM: tc.down, Uses: {1, Recorded},
				} {
					if got := u.Reading(metric); got != want {
						t.Errorf("%v=%v, want %v", metric, got, want)
					}
				}
			}
		})
	}
}

func TestResolveUsageMultisport(t *testing.T) {
	first := usageRow("leg1", "shoes", 1, 8000)
	first.ParentID = "session"
	second := usageRow("leg2", "shoes", 2, 4000)
	second.ParentID = "session"
	next := usageRow("leg3", "boots", 3, 2000)
	next.ParentID = "session"
	excluded := usageRow("secondary", "watch", 1, 8000)
	excluded.ParentID, excluded.IsGroupSecondary = "session", true
	rows := []Assignment{next, second, usageRow("session", "shoes", 0, 50000), first, usageRow("session", "watch", 0, 50000), excluded}
	spans := []Span{
		{"old", "shoes", "sole", usageAt(0), usageAt(2)},
		{"new", "shoes", "sole", usageAt(2), usageAt(3)},
		{"new", "boots", "sole", usageAt(3), time.Time{}},
	}
	got, err := ResolveUsage(rows, spans)
	if err != nil {
		t.Fatal(err)
	}
	type fact struct {
		target, activity, first string
		distance, uses          float64
	}
	var facts []fact
	for _, u := range got {
		if u.SessionID != "session" {
			t.Fatalf("session=%q", u.SessionID)
		}
		if u.Suppressed != (u.GearID == "shoes" && u.ActivityID == "session") {
			t.Fatalf("wrong suppression: %+v", u)
		}
		facts = append(facts, fact{u.Target.ID, u.ActivityID, u.FirstActivityID, u.Reading(DistanceM).Value, u.Reading(Uses).Value})
	}
	want := []fact{
		{"shoes", "session", "", 0, 0}, {"watch", "session", "session", 50000, 1},
		{"shoes", "leg1", "leg1", 8000, 1}, {"old", "leg1", "leg1", 8000, 1},
		{"shoes", "leg2", "leg1", 4000, 0}, {"new", "leg2", "leg2", 4000, 1},
		{"boots", "leg3", "leg3", 2000, 1}, {"new", "leg3", "leg2", 2000, 0},
	}
	if !slices.Equal(facts, want) {
		t.Fatalf("facts=%v, want %v", facts, want)
	}
}

func TestResolveUsageCorrectedStart(t *testing.T) {
	at := usageAt(10)
	spans := []Span{{"old", "bike", "", usageAt(0), at}, {"new", "bike", "", at, time.Time{}}}
	for delta, want := range map[time.Duration]string{5 * time.Minute: "new", 0: "new", -5 * time.Minute: "old"} {
		row := usageRow("trip", "bike", 10, 12000)
		row.StartedAt = at.Add(delta)
		got, err := ResolveUsage([]Assignment{row}, spans)
		if err != nil || len(got) != 2 || got[1].Target.ID != want || got[1].Reading(DistanceM).Value != 12000 {
			t.Fatalf("delta=%v got=%v err=%v", delta, got, err)
		}
	}
}

func TestResolveUsageRejectsInvalidEvidence(t *testing.T) {
	row := usageRow("trip", "bike", 1, 1000)
	for _, rows := range [][]Assignment{
		{{}},
		{row, usageRow("trip", "bike", 2, 1000)},
		{row, usageRow("trip", "bike", 1, 2000)},
		{row, usageRow("trip", "watch", 2, 1000)},
		{usageRow("trip", "bike", 1, math.NaN())},
	} {
		if _, err := ResolveUsage(rows, nil); err == nil {
			t.Errorf("accepted %v", rows)
		}
	}
	for _, spans := range [][]Span{
		{{"p", "a", "", usageAt(1), usageAt(1)}},
		{{"p", "a", "", usageAt(1), time.Time{}}, {"p", "b", "", usageAt(2), time.Time{}}},
	} {
		if _, err := ResolveUsage(nil, spans); err == nil {
			t.Errorf("accepted %v", spans)
		}
	}
}

// A reading no activity can have is missing evidence for its metric only.
func TestAssignmentPossibleReadings(t *testing.T) {
	for _, distance := range []float64{math.NaN(), math.Inf(1), -1, 1e308} {
		row := usageRow("trip", "bike", 1, distance)
		row.MovingTimeS, row.ElapsedTimeS = new(int64(-1)), new(int64(600))
		row.DistanceMOverride = new(math.NaN())
		if _, err := ResolveUsage([]Assignment{row}, nil); err == nil {
			t.Errorf("distance %v: accepted unread evidence", distance)
		}
		got, err := ResolveUsage([]Assignment{row.PossibleReadings()}, nil)
		if err != nil || len(got) != 1 {
			t.Fatalf("distance %v: got %v, %v", distance, got, err)
		}
		for metric, want := range map[Metric]Reading{DistanceM: {}, MovingTimeS: {}, ElapsedTimeS: {600, Recorded}, Uses: got[0].Reading(Uses)} {
			if reading := got[0].Reading(metric); reading != want {
				t.Errorf("distance %v: %s %+v, want %+v", distance, metric, reading, want)
			}
		}
		if got[0].Reading(Uses).Value != 1 {
			t.Errorf("distance %v: the activity does not count", distance)
		}
	}
	// An unknown lift share leaves the own share unknown, unless the lift counts.
	for exclude, want := range map[bool]Reading{false: {}, true: {9000, Recorded}} {
		row := usageRow("ski day", "skis", 1, 9000)
		row.LiftDistanceM, row.ExcludeLiftSubtraction = new(math.NaN()), exclude
		got, err := ResolveUsage([]Assignment{row.PossibleReadings()}, nil)
		if err != nil || len(got) != 1 || got[0].Reading(DistanceM) != want {
			t.Errorf("lift subtraction excluded %t: got %+v, %v, want %+v", exclude, got, err, want)
		}
	}
}

func BenchmarkResolveUsage(b *testing.B) {
	rows := make([]Assignment, 10000)
	for i := range rows {
		rows[i] = usageRow(fmt.Sprint(i), fmt.Sprint(i%10), i, 1000)
	}
	var spans []Span
	for n := range 5 {
		for part := range 200 {
			spans = append(spans, Span{fmt.Sprint(part), fmt.Sprint((part + n) % 10), "", usageAt(2000 * n), usageAt(2000 * (n + 1))})
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		got, err := ResolveUsage(rows, spans)
		if err != nil || len(got) != 210000 {
			b.Fatalf("uses=%d err=%v", len(got), err)
		}
	}
}
