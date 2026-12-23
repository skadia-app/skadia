package workshop

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The pedals sit on the bike from day 5 to 15; first, second and third chain
// follow each other on days 1, 10 and 20.
func TestMountingEffects(t *testing.T) {
	on := func(part, gear, slot string) string {
		return `{"partId":"` + part + `","gearId":"` + gear + `","slot":"` + slot + `"}`
	}
	for _, tc := range []struct {
		name string
		day  int
		part string
		data string
		want string
	}{
		{"already there", 8, "pedals", moves(on("pedals", "bike", "pedals")), "mountIneffective pedals@bike 5-15 until 0"},
		{"elsewhere during a recorded mounting", 8, "pedals", moves(on("pedals", "other", "pedals")), "mountShortens pedals@bike 5-15 until 15"},
		{"before a recorded mounting", 2, "pedals", moves(on("pedals", "other", "pedals")), "mountLimited pedals@bike 5-15 until 5"},
		{"after it", 16, "pedals", moves(on("pedals", "bike", "pedals")), ""},
		{"the holder is taken off by the entry", 12, "spare", moves(`{"partId":"second"}`, on("spare", "bike", "chain")), "mountLimited third@bike 20-0 until 20"},
		{"a swap today", 25, "spare", moves(`{"partId":"third"}`, on("spare", "bike", "chain")), ""},
		{"a transfer today", 25, "third", moves(on("third", "other", "chain")), ""},
		{"a removal", 25, "third", moves(`{"partId":"third"}`), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := chainSwaps()
			j.add("move", "pedals", day(5), "", moves(on("pedals", "bike", "pedals")))
			j.add("move", "pedals", day(15), "", moves(`{"partId":"pedals"}`))
			before, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			j.add("move", tc.part, day(tc.day), "", tc.data)
			after, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			effects, err := MountingEffects(before, after, j.ops[len(j.ops)-1:])
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, e := range effects {
				end, until := 0, 0
				if !e.End.IsZero() {
					end = e.End.Day()
				}
				if !e.Until.IsZero() {
					until = e.Until.Day()
				}
				got = append(got, fmt.Sprintf("%s %s@%s %d-%d until %d", e.Code, e.Other, e.GearID, e.Start.Day(), end, until))
			}
			slices.Sort(got)
			if joined := strings.Join(got, ", "); joined != tc.want {
				t.Fatalf("got %q, want %q", joined, tc.want)
			}
		})
	}
}

// An entry that is corrected or cancelled can end the mounting of a part it
// does not name at another time. Each of them is told, with its new end.
func TestChangedMountings(t *testing.T) {
	inOrder := func(b *workbench) string {
		b.move("", 1, chain("k1"))
		b.move("", 10, off("k1"), chain("k2"))
		b.move("", 20, off("k2"), chain("k3"))
		return b.history[len(b.history)-2].ID
	}
	late := func(b *workbench) string {
		last := b.move("", 20, chain("k2"))
		b.move("", 5, chain("k1"))
		return last
	}
	for name, tc := range map[string]struct {
		recorded func(b *workbench) string
		change   func(b *workbench, entry string)
		want     string
	}{
		"swap moved behind the next one": {inOrder, func(b *workbench, entry string) { b.move(entry, 22, chain("k2")) }, "[k1 1-10 until 20 k3 20- until 22]"},
		"moved earlier":                  {late, func(b *workbench, entry string) { b.move(entry, 12, chain("k2")) }, "[k1 5-20 until 12]"},
		"moved to where it began":        {late, func(b *workbench, entry string) { b.move(entry, 5, chain("k2")) }, "[k1 5-20 until 5]"},
		"cancelled":                      {late, func(b *workbench, entry string) { b.cancel(entry) }, "[k1 5-20 until ]"},
		"moved before a repeated mounting": {func(b *workbench) string {
			b.move("", 5, chain("k1"))
			b.move("", 12, chain("k1"))
			b.move("", 20, chain("k2"))
			return b.history[len(b.history)-1].ID
		}, func(b *workbench, entry string) { b.move(entry, 5, chain("k2")) }, "[k1 5-20 until 5 resumes 12]"},
		"moved between a mounting and its repetition": {func(b *workbench) string {
			b.move("", 5, chain("k1"))
			b.move("", 12, chain("k1"))
			b.move("", 20, chain("k2"))
			return b.history[len(b.history)-1].ID
		}, func(b *workbench, entry string) { b.move(entry, 10, chain("k2")) }, "[k1 5-20 until 10 resumes 12]"},
		"cancelled between two mountings": {func(b *workbench) string {
			b.move("", 10, chain("k2"))
			entry := b.history[len(b.history)-1].ID
			b.move("", 5, chain("k1"))
			b.move("", 12, off("k2"), chain("k1"))
			return entry
		}, func(b *workbench, entry string) { b.cancel(entry) }, "[k1 5-10 until ]"},
		"named by the entry": {inOrder, func(b *workbench, entry string) { b.move(entry, 12, off("k1"), chain("k2")) }, "[]"},
		"saved unchanged":    {late, func(b *workbench, entry string) { b.move(entry, 20, chain("k2")) }, "[]"},
	} {
		b := newWorkbench(t)
		entry := tc.recorded(b)
		before, err := Replay(b.history)
		if err != nil {
			t.Fatal(err)
		}
		tc.change(b, entry)
		after, err := Replay(b.history)
		if err != nil {
			t.Fatal(err)
		}
		effects, err := ChangedMountings(before, after, b.history[len(b.history)-1:])
		if err != nil {
			t.Fatal(err)
		}
		on := func(at time.Time) string {
			if at.IsZero() {
				return ""
			}
			return fmt.Sprint(int(at.Sub(b.start).Hours() / 24))
		}
		got := []string{}
		for _, e := range effects {
			text := fmt.Sprintf("%s %s-%s until %s", e.PartID, on(e.Start), on(e.End), on(e.Until))
			if !e.Resumes.IsZero() {
				text += " resumes " + on(e.Resumes)
			}
			got = append(got, text)
		}
		if fmt.Sprint(got) != tc.want {
			t.Errorf("%s: %v, want %s", name, got, tc.want)
		}
	}
}
