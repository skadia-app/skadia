package workshop

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestReplayWorkshopHistory(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	gear := Target{GearTarget, "bike"}
	part := Target{PartTarget, "wheel"}
	event := func(id string, sequence int64, target Target, kind, data string) Operation {
		return Operation{ID: id, RequestID: id, Sequence: sequence, At: at, Kind: kind, Target: target, Data: json.RawMessage(data), Source: "manual", Version: 1}
	}
	state := event("state", 1, gear, "status", `{"state":"active"}`)
	attach := event("attach", 2, part, "move", `{"moves":[{"partId":"wheel","gearId":"bike","slot":"front","exclusive":true}]}`)
	detach := event("remove", 3, part, "move", `{"moves":[{"partId":"wheel"}]}`)
	detach.At = at.Add(time.Hour)
	cancel := event("cancel", 4, part, "cancel", `{}`)
	cancel.Supersedes = detach.ID
	balance := event("balance", 5, part, "opening", `{"balances":{"distance_m":200}}`)
	history := []Operation{state, attach, detach, cancel, balance}
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Lifecycle.At(part, detach.At).Active || len(p.Timeline.Effective) != 1 || p.Openings[part][DistanceM].Value != 200 {
		t.Fatalf("projection %+v", p)
	}
	for _, bad := range []Operation{
		event("other", 6, part, "opening", `{"balances":{"distance_m":201}}`),
		event("loop", 6, part, "move", `{"moves":[{"partId":"wheel","parentId":"wheel"}]}`),
		event("stored", 6, part, "status", `{"state":"retired"}`),
		event("unknown", 6, gear, "status", `{"state":"active","accidental":true}`),
	} {
		if _, err := Replay(append(history, bad)); err == nil {
			t.Errorf("accepted %s", bad.ID)
		}
	}
}

func TestReplayCounterShare(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	part := Target{PartTarget, "chain"}
	opening := Operation{ID: "o", RequestID: "r", Sequence: 1, At: t0, Kind: "opening", Target: part, Source: "manual", Version: 1, Data: json.RawMessage(`{"balances":{"distance_m":500000}}`)}
	share := Operation{ID: "s", RequestID: "r", Sequence: 2, At: t0, Kind: "share", Target: part, Source: "manual", Version: 1, Data: json.RawMessage(`{"since":"2025-12-01T01:00:00+01:00","balances":{"distance_m":35000}}`)}
	history := []Operation{opening, share}
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	if p.Confirmed(part, start)[DistanceM] != 35000 || p.Confirmed(part, start.Add(time.Second)) != nil {
		t.Fatalf("share scope: %+v", p)
	}
	for _, bad := range []string{
		`{"since":"2025-12-01T00:00:00Z","balances":{"activity_count":5}}`,
		`{"since":"2026-01-01T00:00:00Z","balances":{"distance_m":1000}}`,
		`{"balances":{"distance_m":1000}}`,
	} {
		invalid := share
		invalid.Data = json.RawMessage(bad)
		if _, err := Replay([]Operation{opening, invalid}); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	cancel := Operation{ID: "c", RequestID: "q", Sequence: 3, At: t0.Add(time.Hour), Kind: "cancel", Target: part, Source: "manual", Version: 1, Data: json.RawMessage(`{}`), Supersedes: opening.ID}
	// The error names the share that depends on the cancelled opening.
	if _, err := Replay(append(history, cancel)); err == nil {
		t.Fatal("cancelled opening with a live confirmation")
	} else if dep, ok := errors.AsType[*DependentOperationError](err); !ok || dep.OperationID != share.ID {
		t.Fatalf("dependent share not named: %v", err)
	}
	cancelShare := cancel
	cancelShare.ID = "d"
	cancelShare.Sequence++
	cancelShare.Supersedes = share.ID
	if _, err := Replay(append(history, cancel, cancelShare)); err != nil {
		t.Fatal(err)
	}
}

// A part entered as new can turn out to have been in use before.
func TestReplayEarlierUseOfNewPart(t *testing.T) {
	at := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	part := Target{PartTarget, "p"}
	entered := Operation{ID: "new", Sequence: 1, At: at, Kind: "create", Target: part}
	for name, tc := range map[string]struct {
		days int
		want []string
	}{"before": {-5, nil}, "after": {5, []string{StatusNew}}} {
		move := Operation{ID: "on", Sequence: 2, At: at.AddDate(0, 0, tc.days), Kind: "move", Target: part, Version: 1, Data: json.RawMessage(`{"moves":[{"partId":"p","gearId":"g"}]}`)}
		e, err := DecodeEffects(move)
		if err != nil {
			t.Fatal(err)
		}
		p := Projection{Statuses: []StatusChange{{Target: part, At: at, State: StatusNew}}}
		p.settlePlaces([]Operation{entered, move}, map[string]Effects{"on": e})
		var got []string
		for _, s := range p.Statuses {
			got = append(got, s.State)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestReplayEvidenceSettlesUnprovenPlace(t *testing.T) {
	at := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	part := Target{PartTarget, "p"}
	op := func(id string, sequence int64, days int, kind, data string) Operation {
		return Operation{ID: id, RequestID: id, Sequence: sequence, At: at.AddDate(0, 0, days), Kind: kind, Target: part, Data: json.RawMessage(data), Source: "manual", Version: 1}
	}
	for name, tc := range map[string]struct {
		ops   []Operation
		state string
	}{
		"none":    {nil, StatusUnknown},
		"stored":  {[]Operation{op("s", 2, -5, "status", `{"state":"stored"}`)}, StatusStored},
		"retired": {[]Operation{op("s", 2, -5, "status", `{"state":"retired"}`)}, StatusRetired},
		"removed": {[]Operation{op("on", 2, -5, "move", `{"moves":[{"partId":"p","gearId":"g"}]}`), op("off", 3, -2, "move", `{"moves":[{"partId":"p"}]}`)}, StatusStored},
	} {
		p := Projection{Statuses: []StatusChange{{Target: part, At: at, State: StatusUnknown, GearID: "g"}}}
		effects := map[string]Effects{}
		var changes []Change
		for _, o := range tc.ops {
			e, err := DecodeEffects(o)
			if err != nil {
				t.Fatal(err)
			}
			effects[o.ID] = e
			if e.State != "" {
				p.Statuses = append(p.Statuses, StatusChange{Target: part, At: o.At, State: e.State})
			}
			if len(e.Moves) > 0 {
				changes = append(changes, Change{ID: o.ID, At: o.At, Moves: e.Moves})
			}
		}
		p.settlePlaces(tc.ops, effects)
		timeline, err := BuildTimeline(changes)
		if err != nil {
			t.Fatal(err)
		}
		l, err := BuildLifecycle(timeline, p.Statuses)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := l.At(part, at.AddDate(0, 0, 5)).State; got != tc.state {
			t.Errorf("%s: %s, want %s", name, got, tc.state)
		}
	}
}

// An opening already includes the rides before it. Its share covers the
// rides from the service instant up to, but excluding, the opening.
func TestReplayShareAgainstRecordedUsage(t *testing.T) {
	target := Target{GearTarget, "bike"}
	since, at := counterAt(3), counterAt(5)
	for _, tc := range []struct {
		name                  string
		before, during, share float64
		conflict              bool
	}{
		{"exceeds remainder", 80000, 20000, 50000, true},
		{"exact remainder", 80000, 20000, 20000, false},
		{"fractional remainder", 1.4, 20000, 99998.6, false},
		{"below proven share", 30000, 20000, 19999, true},
		{"unmeasured usage fits", 30000, 20000, 50000, false},
		{"unmeasured usage cannot fit", 50001, 20000, 50000, true},
		{"empty remainder", 100000, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops := shareTestOps(t, target, since, at, DistanceM, 100000, tc.share)
			p, err := Replay(ops)
			if err != nil {
				t.Fatal(err)
			}
			rows := []Assignment{
				counterRow(1, "bike", tc.before), counterRow(2, "bike", 0),
				counterRow(3, "bike", tc.during), counterRow(4, "bike", 0),
				counterRow(5, "bike", 10000),
			}
			rows[1].DistanceM, rows[3].DistanceM = nil, nil
			x := counterIndex(t, rows)
			for _, added := range ops {
				err := p.CheckShares(Projection{}, []Operation{added}, x)
				dep, ok := errors.AsType[*DependentOperationError](err)
				if tc.conflict && (!ok || dep.OperationID != "share") || !tc.conflict && err != nil {
					t.Errorf("adding %s: %v, want conflict %v", added.Kind, err, tc.conflict)
				}
			}
			if err := p.CheckShares(Projection{}, nil, x); err != nil {
				t.Errorf("stored history: %v", err)
			}
			q := CounterQuery{Target: target, Mode: Running, Start: since, Openings: p.Openings[target], Confirmed: p.Confirmed(target, since)}
			c := countFor(t, x, q)[DistanceM]
			want, source := tc.share+10000, FromConfirmation
			if tc.conflict {
				want, source = tc.during+10000, FromActivities
			}
			if c.Conflict != tc.conflict || c.Complete == tc.conflict || c.Source != source || c.Value != want || c.Minimum != want {
				t.Errorf("running counter %+v, want %s %v", c, source, want)
			}
		})
	}
}

// shareTestOps records an opening balance and the share of it since an earlier instant.
func shareTestOps(t *testing.T, target Target, since, at time.Time, metric Metric, opening, share float64) []Operation {
	t.Helper()
	return []Operation{
		mergeTestOp(t, 1, "opening", at, "opening", target, Effects{Balances: map[Metric]float64{metric: opening}}),
		mergeTestOp(t, 2, "share", at, "share", target, Effects{Since: since, Balances: map[Metric]float64{metric: share}}),
	}
}

// Cancelling the replacement of an imported opening brings that one back. A
// share that only fitted the replacement has to be corrected with it.
func TestCheckSharesAfterOpeningIsRestored(t *testing.T) {
	target := Target{PartTarget, "chain"}
	since, at := counterAt(2), counterAt(4)
	replay := func(opening float64) Projection {
		p, err := Replay(shareTestOps(t, target, since, at, DistanceM, opening, 45000))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	added := []Operation{{ID: "undo", Kind: "cancel", Target: target}}
	x := counterIndex(t, nil)
	err := replay(35000).CheckShares(replay(48000), added, x)
	if dep, ok := errors.AsType[*DependentOperationError](err); !ok || dep.OperationID != "share" {
		t.Errorf("restored opening below the share: %v", err)
	}
	if err := replay(35000).CheckShares(replay(35000), added, x); err != nil {
		t.Errorf("unrelated cancellation: %v", err)
	}
}

func TestReplayShareDisplayPrecision(t *testing.T) {
	target := Target{GearTarget, "bike"}
	since, at := counterAt(2), counterAt(4)
	for _, tc := range []struct {
		name                                 string
		metric                               Metric
		before, during, opening, share, want float64
		conflict                             bool
	}{
		{"kilometres", DistanceM, 1000, 1009, 2009, 1008.9999999999999, 1009, false},
		{"decimal sum", DistanceM, 0.1, 0.2, 0.3, 0.2, 0.2, false},
		{"hours", MovingTimeS, 0, 3601, 8000, 3600, 3601, false},
		{"miles", DistanceM, 0, 1610, 3000, 1609.344, 1610, false},
		{"rounded up remainder", MovingTimeS, 4001, 3000, 7600, 3600, 3599, false},
		{"three significant digits", MovingTimeS, 0, 0, 5, 5.004, 5, false},
		{"too precise for five seconds", MovingTimeS, 0, 0, 5, 5.005, 0, true},
		{"explicit precision", MovingTimeS, 0, 3601, 8000, 3600.5, 3601, true},
		{"outside display precision", MovingTimeS, 0, 3602, 8000, 3600, 3602, true},
		{"large total", DistanceM, 99999000, 1000, 1e8, 1001, 1000, true},
		{"whole counts", Uses, 0, 0, 10000000, 10000000, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops := shareTestOps(t, target, since, at, tc.metric, tc.opening, tc.share)
			p, err := Replay(ops)
			if err != nil {
				t.Fatal(err)
			}
			rows := []Assignment{counterRow(1, "bike", tc.before), counterRow(2, "bike", tc.during)}
			rows[0].MovingTimeS, rows[1].MovingTimeS = new(int64(tc.before)), new(int64(tc.during))
			x := counterIndex(t, rows)
			if err := p.CheckShares(Projection{}, ops, x); (err != nil) != tc.conflict {
				t.Errorf("share check: %v", err)
			}
			q := CounterQuery{Target: target, Mode: Running, Start: since, Openings: p.Openings[target], Confirmed: p.Confirmed(target, since)}
			got := countFor(t, x, q)[tc.metric]
			if got.Conflict != tc.conflict || got.Complete == tc.conflict || got.Value != tc.want || got.Minimum != tc.want {
				t.Errorf("counter %+v, want %v", got, tc.want)
			}
			if c := countFor(t, x, CounterQuery{Target: target, Mode: Lifetime, Openings: p.Openings[target]})[tc.metric]; c.Conflict {
				t.Errorf("lifetime conflict: %+v", c)
			}
		})
	}
}
