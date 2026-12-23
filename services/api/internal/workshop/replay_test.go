package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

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
