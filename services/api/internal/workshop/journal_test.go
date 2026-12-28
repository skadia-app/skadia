package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestJournalOrderAndCorrections(t *testing.T) {
	at := time.Date(2026, 1, 1, 13, 0, 0, 123456000, time.UTC)
	op := func(id string, sequence int64) Operation {
		return Operation{ID: id, Sequence: sequence, RequestID: "r" + id, At: at, Kind: "move", Version: 1, Source: "manual", Target: Target{PartTarget, "tire"}, Data: json.RawMessage(`{}`)}
	}
	change := op("change", 1)
	after := op("after", 2)
	before := op("before", 3)
	before.BeforeID = change.ID
	fix := op("correction", 4)
	fix.Supersedes = change.ID
	cancel := op("cancel", 5)
	cancel.Kind = "cancel"
	cancel.Supersedes = before.ID
	moved := op("moved", 6)
	moved.Supersedes = fix.ID
	moved.At = at.Add(time.Hour)
	input := []Operation{change, after, before, fix, cancel, moved}
	for n, want := range map[int][]string{0: {}, 2: {"change", "after"}, 3: {"before", "change", "after"}, 4: {"before", "correction", "after"}, 5: {"correction", "after"}, 6: {"after", "moved"}} {
		events := slices.Clone(input[:n])
		slices.Reverse(events)
		got, err := ActiveOperations(events)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for i, e := range got {
			if e.Order < 1 || (i > 0 && got[i-1].At.Equal(e.At) && got[i-1].Order >= e.Order) {
				t.Fatalf("invalid order %v", got)
			}
			ids = append(ids, e.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("n=%d got %v want %v", n, ids, want)
		}
		if n > 0 && (events[0].ID != input[n-1].ID || events[0].Order != 0) {
			t.Fatal("mutated recorded history")
		}
	}
	for _, bad := range []Operation{
		{ID: "bad", Sequence: 7},
		op("after", 7), op("new", 1),
		func() Operation { v := op("new", 7); v.Supersedes = change.ID; return v }(),
		func() Operation { v := op("new", 7); v.BeforeID = "unknown"; return v }(),
		func() Operation { v := op("new", 7); v.BeforeID = moved.ID; return v }(),
		func() Operation { v := op("new", 7); v.Kind = "cancel"; return v }(),
	} {
		if _, err := ActiveOperations(append(slices.Clone(input), bad)); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestPermanentEntriesTakeNoCorrection(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for kind, correctable := range map[string]bool{
		"move": true, "work": true, "status": true, "opening": true, "edit": true, "cost": true, "service": true,
		"merge": false, "create": false, "approve": false, "conversion": false, "takeover": false, "assignmentReview": false,
	} {
		first := Operation{ID: "first", RequestID: "r", Sequence: 1, At: at, Kind: kind, Version: 1, Source: "user",
			Target: Target{PartTarget, "part"}, Data: json.RawMessage(`{}`)}
		cancel := first
		cancel.ID, cancel.Sequence, cancel.Kind, cancel.Supersedes = "second", 2, "cancel", "first"
		_, err := ActiveOperations([]Operation{first, cancel})
		if first.Correctable() != correctable || (err == nil) != correctable {
			t.Errorf("%s: correctable %t, cancellation %v", kind, first.Correctable(), err)
		}
	}
}

func TestMergedCorrectionRequiresPriorConfirmation(t *testing.T) {
	for _, kind := range []string{PartTarget, GearTarget} {
		source, primary := Target{kind, "a"}, Target{kind, "b"}
		for _, action := range []string{"service", "cost", "opening", "share"} {
			t.Run(kind+"/"+action, func(t *testing.T) {
				first := mergeTestOp(t, 1, "original", day(1), action, source, Effects{})
				merge := mergeTestOp(t, 2, "merge", day(5), "merge", source, Effects{Merge: &Merge{PrimaryID: primary.ID}})
				fix := mergeTestOp(t, 3, "fix", day(2), action, primary, Effects{})
				fix.Supersedes = first.ID
				cancel := mergeTestOp(t, 4, "cancel", day(3), "cancel", primary, Effects{})
				cancel.Supersedes = fix.ID
				got, err := ActiveOperations([]Operation{fix, first, cancel, merge})
				if err != nil || len(got) != 1 || got[0].ID != merge.ID {
					t.Fatalf("backdated correction and cancellation: %v %v", got, err)
				}
				for _, wrong := range []Target{source, {kind, "other"}, {"account", primary.ID}} {
					bad := fix
					bad.Target = wrong
					if _, err := ActiveOperations([]Operation{first, merge, bad}); err == nil {
						t.Errorf("accepted target %+v", wrong)
					}
				}
				fix.Kind = "status"
				if _, err := ActiveOperations([]Operation{first, merge, fix}); err == nil {
					t.Error("accepted a different kind")
				}
				fix.Kind, merge.Sequence = action, 4
				if _, err := ActiveOperations([]Operation{first, merge, fix}); err == nil {
					t.Error("later confirmation authorized earlier edit")
				}
			})
		}
	}
}
