package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// Moving an operation away and back to its instant restores its place
// among the operations recorded there. An explicit anchor still wins.
func TestJournalCorrectionReturnsToItsPlace(t *testing.T) {
	at := time.Date(2026, 1, 1, 13, 0, 0, 0, time.UTC)
	op := func(id string, sequence int64, when time.Time, supersedes string) Operation {
		return Operation{ID: id, Sequence: sequence, RequestID: "r" + id, At: when, Kind: "move", Version: 1, Source: "manual",
			Target: Target{PartTarget, "tire"}, Data: json.RawMessage(`{}`), Supersedes: supersedes}
	}
	history := []Operation{
		op("a", 1, at, ""), op("b", 2, at, ""), op("c", 3, at, ""),
		op("a-away", 4, at.Add(time.Hour), "a"), op("a-back", 5, at, "a-away"),
	}
	ids := func(ops []Operation) []string {
		var out []string
		for _, o := range ops {
			out = append(out, o.ID)
		}
		return out
	}
	got, err := ActiveOperations(history)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a-back", "b", "c"}; !slices.Equal(ids(got), want) || got[0].Order != 1 || got[2].Order != 3 {
		t.Fatalf("got %v want %v", got, want)
	}
	anchored := op("a-anchored", 6, at, "a-back")
	anchored.BeforeID = "c"
	moved := slices.Concat(history[:4], []Operation{func() Operation { o := op("a-back", 5, at, "a-away"); o.BeforeID = "c"; return o }()})
	if got, err = ActiveOperations(moved); err != nil || !slices.Equal(ids(got), []string{"b", "a-back", "c"}) {
		t.Fatalf("anchored return = %v, %v", ids(got), err)
	}
	if got, err = ActiveOperations(append(slices.Clone(history), anchored)); err != nil || !slices.Equal(ids(got), []string{"b", "a-anchored", "c"}) {
		t.Fatalf("anchored correction = %v, %v", ids(got), err)
	}
}
