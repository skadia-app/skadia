package activitytime

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestWindowTimerEvidence(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	stop := func(s int) model.EventRecord { return model.EventRecord{Timestamp: at(s), EventType: 4} }
	run := func(s int) model.EventRecord { return model.EventRecord{Timestamp: at(s)} }
	for _, tc := range []struct {
		name   string
		timer  *int
		events []model.EventRecord
		want   int
	}{
		{"events without summary", nil, []model.EventRecord{stop(0), run(20)}, -1},
		{"explicit zero", new(0), nil, 0},
		{"continuous", new(100), nil, 50},
		{"unlocated", new(80), nil, -1},
		{"leading stop", new(80), []model.EventRecord{stop(0), run(20)}, 30},
		{"mismatch", new(80), []model.EventRecord{run(0), stop(100)}, -1},
		{"tied transitions", new(80), []model.EventRecord{run(30), stop(30), stop(0), run(20)}, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := Window{Start: start, End: at(100), Timer: tc.timer}
			got := w.Clip(start, at(50), tc.events)
			if got.Elapsed() != 50 || (got.Timer == nil) != (tc.want < 0) || got.Timer != nil && *got.Timer != tc.want {
				t.Fatalf("window %+v want timer %d", got, tc.want)
			}
		})
	}
	if (Window{Start: start, End: start.Add(1500 * time.Millisecond)}).Elapsed() != 2 {
		t.Fatal("expected nearest second")
	}
}

func TestUnionTimerEvidence(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	a := Window{Start: start, End: at(100), Timer: new(40)}
	b := Window{Start: at(30), End: at(50), Timer: new(20)}
	if Union([]Window{a, b}).Timer != nil {
		t.Fatal("opaque overlap")
	}
	if w := Union([]Window{a, {Start: at(200), End: at(210), Timer: new(5)}}); w.Timer == nil || *w.Timer != 45 || w.Elapsed() != 210 {
		t.Fatalf("disjoint: %+v", w)
	}
	if Union([]Window{a, {Start: at(200), End: at(210)}}).Timer != nil {
		t.Fatal("unknown second leg")
	}
	events := []model.EventRecord{{Timestamp: at(20), EventType: 4}, {Timestamp: at(80)}}
	w, transitions := Combine([]Source{{Window: a, Events: events}, {Window: b}})
	if w.Timer == nil || *w.Timer != 60 {
		t.Fatalf("union: %+v", w)
	}
	part := w.Clip(at(10), at(60), transitions)
	if part.Timer == nil || *part.Timer != 30 {
		t.Fatalf("union cut: %+v", part)
	}
}

func TestMovementDoesNotFillAnUnrelatedGap(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	next := end.Add(8 * time.Hour)
	if got := Moving([]Movement{{start, end, 3600}, {start, end, 3600}, {next, next.Add(time.Hour), 1800}}); got != 5400 {
		t.Fatalf("moving=%d", got)
	}
}

func TestMovementRoundsWithinWholeWindow(t *testing.T) {
	start := time.Unix(1, 0)
	mid := start.Add(600 * time.Millisecond)
	end := mid.Add(600 * time.Millisecond)
	if got := Moving([]Movement{{Start: start, End: mid, Seconds: 1}, {Start: mid, End: end, Seconds: 1}}); got != 1 {
		t.Errorf("rounded movement=%d, want 1", got)
	}
}

func TestWindowTimerStateBeforeFirstTransition(t *testing.T) {
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	events := []model.EventRecord{{Timestamp: at(20)}, {Timestamp: at(100), EventType: 4}}
	for _, tc := range []struct {
		timer int
		want  *int
	}{
		{80, new(30)},  // the first start began the timer
		{100, new(50)}, // the start repeated a running timer
		{90, nil},      // the summary fits neither
	} {
		w := Window{Start: start, End: at(120), Timer: &tc.timer}
		got := w.Clip(start, at(50), events).Timer
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("timer %d: clipped to %v, want %v", tc.timer, got, tc.want)
		}
	}
}

func TestStoredWindow(t *testing.T) {
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	for _, tc := range []struct {
		name    string
		end     *time.Time
		elapsed *int
		want    time.Time
		known   bool
	}{
		{"end", &end, new(60), end, true},
		{"start repeated as end", &start, new(60), start.Add(time.Minute), true},
		{"no end", nil, new(60), start.Add(time.Minute), true},
		{"zero length", &start, nil, start, true},
		{"unknown", nil, nil, start, false},
	} {
		w, known := Stored(start, tc.end, tc.elapsed, nil)
		if !w.Start.Equal(start) || !w.End.Equal(tc.want) || known != tc.known {
			t.Errorf("%s: %v known=%v", tc.name, w, known)
		}
	}
}

func TestCombineConsecutiveSubsecondTimers(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	exact := 50500 * time.Millisecond
	laps := make([]Source, 40)
	for i := range laps {
		from := start.Add(time.Duration(i) * exact).Truncate(time.Second)
		laps[i] = Source{Start: from, End: from.Add(exact), Timer: new(51), Exact: &exact}
	}
	if w, _ := CombineRoundedLaps(laps); w.Timer == nil || *w.Timer != 2020 {
		t.Fatalf("timer %v, want 2020", w.Timer)
	}
	// Laps that really overlap are not consecutive.
	laps[1].Start = start.Add(10 * time.Second)
	if _, consecutive := consecutiveTimer(laps[:2]); consecutive {
		t.Fatal("overlapping laps were summed")
	}
}

func TestCombineOverlappingLapsAndRoundedTimer(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	lap := func(from, to, timer int) Source {
		return Source{Start: at(from), End: at(to), Timer: &timer, Exact: new(time.Duration(timer) * time.Second)}
	}
	if w, _ := Combine([]Source{lap(0, 60, 60), lap(10, 70, 60)}); w.Timer == nil || *w.Timer != 70 {
		t.Errorf("overlapping laps: timer %v, want 70", w.Timer)
	}
	// One second short in every lap: the sum is known, its place is not.
	short := make([]Source, 40)
	for i := range short {
		short[i] = lap(i*60, (i+1)*60, 59)
	}
	w, transitions := Combine(short)
	if w.Timer == nil || *w.Timer != 2360 {
		t.Fatalf("timer %v, want 2360", w.Timer)
	}
	if part := w.Clip(at(0), at(1200), transitions); part.Timer != nil && *part.Timer > 1181 {
		t.Errorf("clipped timer %d exceeds the recorded share", *part.Timer)
	}
	// The summary and the transitions round separately.
	events := []model.EventRecord{{Timestamp: at(40), EventType: 4}, {Timestamp: at(60)}}
	rounded := Window{Start: start, End: at(100), Timer: new(81)}
	if got := rounded.Clip(start, at(50), events); got.Timer == nil || *got.Timer != 40 {
		t.Errorf("timer one second off: clipped to %v, want 40", got.Timer)
	}
}

func TestCombinePreservesIsolatedReportedTimers(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	source := func(from, to, timer int) Source {
		return Source{
			Start: start.Add(time.Duration(from) * time.Second),
			End:   start.Add(time.Duration(to) * time.Second), Timer: &timer,
		}
	}
	for _, tc := range []struct {
		name    string
		sources []Source
		want    int
	}{
		{"single one second", []Source{source(0, 100, 1)}, 1},
		{"single near full", []Source{source(0, 60, 59)}, 59},
		{"separated near full", []Source{source(0, 60, 59), source(120, 180, 59)}, 118},
		{"adjacent near full", []Source{source(0, 60, 59), source(60, 120, 59)}, 118},
		{"separated one second", []Source{source(0, 100, 1), source(200, 300, 1)}, 2},
		{"isolated beside resolved overlap", []Source{source(0, 60, 60), source(30, 90, 60), source(120, 220, 1)}, 91},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, transitions := Combine(tc.sources)
			if w.Timer == nil || *w.Timer != tc.want {
				t.Fatalf("timer=%v, want %d", w.Timer, tc.want)
			}
			if len(transitions) != 0 {
				t.Fatalf("unlocated pauses produced transitions: %+v", transitions)
			}
		})
	}
}

func TestCombineUnlocatedRoundedOverlapStaysUnknown(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, events := range [][]model.EventRecord{nil, {{Timestamp: start.Add(time.Hour), EventType: 4}}} {
		for _, timer := range []int{1, 99} {
			w, transitions := Combine([]Source{
				{Start: start, End: start.Add(100 * time.Second), Timer: &timer, Events: events},
				{Start: start.Add(30 * time.Second), End: start.Add(90 * time.Second), Timer: new(60)},
			})
			if w.Timer != nil || len(transitions) != 0 {
				t.Fatalf("timer %d: ambiguous overlap yielded timer=%v transitions=%v", timer, w.Timer, transitions)
			}
		}
	}
}

func TestCombineMixedPrecisionIsolatedTimers(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	sources := []Source{
		{Start: start, End: start.Add(10 * time.Second), Timer: new(1), Exact: new(1400 * time.Millisecond)},
		{Start: start.Add(20 * time.Second), End: start.Add(30 * time.Second), Timer: new(1), Exact: new(1400 * time.Millisecond)},
		{Start: start.Add(40 * time.Second), End: start.Add(50 * time.Second), Timer: new(1)},
	}
	w, transitions := Combine(sources)
	if w.Timer == nil || *w.Timer != 4 || len(transitions) != 0 {
		t.Fatalf("timer=%v transitions=%v, want rounded sum of 3.8 seconds and no location", w.Timer, transitions)
	}
}

func TestCombineExactAmountDoesNotLocateWholeSecondPause(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	w, transitions := Combine([]Source{{
		Start: start, End: start.Add(time.Minute), Timer: new(59),
		Exact: new(59 * time.Second),
	}})
	if w.Timer == nil || *w.Timer != 59 || len(transitions) != 0 {
		t.Fatalf("timer=%v transitions=%v, want known amount with unknown pause location", w.Timer, transitions)
	}
}

func TestCombineExactOverlappingPartialTimerStaysUnknown(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	w, transitions := Combine([]Source{
		{Start: start, End: start.Add(100 * time.Second), Timer: new(1), Exact: new(time.Second)},
		{Start: start.Add(99 * time.Second), End: start.Add(159 * time.Second), Timer: new(60), Exact: new(time.Minute)},
	})
	if w.Timer != nil || len(transitions) != 0 {
		t.Fatalf("unlocated one-second overlap yielded timer=%v transitions=%v", w.Timer, transitions)
	}
}

func TestCombineExactTimersUseLiteralBounds(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	source := func(from, to int) Source {
		return Source{Start: at(from), End: at(to), Timer: new(to - from), Exact: new(at(to).Sub(at(from)))}
	}
	for mode, combine := range map[string]func([]Source) (Window, []model.EventRecord){
		"literal":     Combine,
		"rounded lap": CombineRoundedLaps,
	} {
		t.Run(mode+"/one-second gap", func(t *testing.T) {
			w, transitions := combine([]Source{source(0, 60), source(61, 121)})
			if w.Timer == nil || *w.Timer != 120 {
				t.Fatalf("timer=%v, want 120", w.Timer)
			}
			gap := w.Clip(at(60), at(61), transitions)
			if gap.Timer == nil || *gap.Timer != 0 {
				t.Fatalf("timer inside gap=%v, want 0", gap.Timer)
			}
		})
		t.Run(mode+"/one-second overlap", func(t *testing.T) {
			w, _ := combine([]Source{source(0, 60), source(59, 119), source(200, 260)})
			if w.Timer == nil || *w.Timer != 179 {
				t.Fatalf("timer=%v, want 179", w.Timer)
			}
		})
	}
}

func TestCombinePartialTimerRequiresLocatedPause(t *testing.T) {
	start := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	for _, tc := range []struct {
		name   string
		events []model.EventRecord
		want   *int
	}{
		{"start at beginning", []model.EventRecord{{Timestamp: at(0)}}, nil},
		{"stop at end", []model.EventRecord{{Timestamp: at(100), EventType: 4}}, nil},
		{"stop two seconds before end", []model.EventRecord{{Timestamp: at(98), EventType: 4}}, new(98)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := Combine([]Source{
				{Start: at(0), End: at(100), Timer: new(99), Events: tc.events},
				{Start: at(30), End: at(90), Timer: new(60)},
			})
			if (w.Timer == nil) != (tc.want == nil) || w.Timer != nil && *w.Timer != *tc.want {
				t.Fatalf("timer=%v, want %v", w.Timer, tc.want)
			}
		})
	}
}
