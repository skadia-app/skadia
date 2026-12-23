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
