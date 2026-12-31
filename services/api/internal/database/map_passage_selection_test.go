package database

import (
	"context"
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

func checkMapSelection(t *testing.T, input []mapPassageCandidate, want ...mapPassageCandidate) {
	t.Helper()
	for range 2 {
		before := slices.Clone(input)
		got, err := selectMapPassages(t.Context(), "main", input)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
		if !reflect.DeepEqual(input, before) {
			t.Fatal("selection changed the input")
		}
		slices.Reverse(input)
	}
}

func TestSelectMapPassagesDirections(t *testing.T) {
	course := testMapPassageCourse(t, mapPassageControls(0, 120))
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 10},
		passageSample{48, 0, 30}, passageSample{72, 120, 60})
	forward, reverse, err := course.measure(t.Context(), rec, allowMapPassageEdge)
	if err != nil || len(forward) != 2 || len(reverse) != 1 {
		t.Fatalf("forward %d reverse %d: %v", len(forward), len(reverse), err)
	}
	firstLeg := passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 20})
	leg, _, err := course.measure(t.Context(), firstLeg, allowMapPassageEdge)
	if err != nil || len(leg) != 1 {
		t.Fatalf("first leg: %v, %v", leg, err)
	}
	start := checkpointSecond(0)
	first := mapPassageCandidate{"main", "main", start, forward[0]}
	second := mapPassageCandidate{"main", "main", start, forward[1]}
	part := mapPassageCandidate{"part", "main", start, leg[0]}
	other := mapPassageCandidate{"other", "other", start.Add(-time.Minute), forward[0]}
	back := mapPassageCandidate{"other", "other", other.DeviceStart, reverse[0]}

	// Keep the part's own metrics and evidence, plus the cross-sport repeat.
	checkMapSelection(t, []mapPassageCandidate{first, other, part, second}, part, second)
	// A filter can remove the combined track without hiding the part.
	checkMapSelection(t, []mapPassageCandidate{part, other}, part)
	// Main has no return passage in this search.
	checkMapSelection(t, []mapPassageCandidate{back}, back)
	checkMapSelection(t, nil)
}

// Use microseconds so all these distinct intervals have the same displayed duration.
func selectionPassage(id string, from, to int) mapPassageCandidate {
	at := checkpointSecond(0)
	return mapPassageCandidate{id, "main", at, CheckpointPassage{
		StartedAt:    at.Add(time.Duration(from) * time.Microsecond),
		FinishedAt:   at.Add(time.Duration(to) * time.Microsecond),
		ElapsedTimeS: 1, OccurrenceHash: id + "-" + strconv.Itoa(from),
	}}
}

func TestSelectMapPassagesDevice(t *testing.T) {
	a, b := selectionPassage("a", 10, 12), selectionPassage("a", 20, 22)
	a.DeviceID, b.DeviceID = "a", "a"
	z := selectionPassage("0", 30, 50) // The leg ID sorts before a, the device ID after it.
	z.DeviceID = "z"
	main := selectionPassage("main", 40, 60)
	main.DeviceStart = main.DeviceStart.Add(5 * time.Microsecond)
	checkMapSelection(t, []mapPassageCandidate{a, z, main, b}, main)
	checkMapSelection(t, []mapPassageCandidate{b, z, a}, a, b)
	z.DeviceStart = z.DeviceStart.Add(-time.Microsecond)
	checkMapSelection(t, []mapPassageCandidate{b, z, a}, z)
}

func TestSelectMapPassagesCopies(t *testing.T) {
	p := selectionPassage
	a, b := p("main", 10, 20), p("main", 30, 40)
	c := p("main", 50, 60)
	t.Run("touching boundaries", func(t *testing.T) {
		leg := p("leg", 20, 30)
		checkMapSelection(t, []mapPassageCandidate{b, leg, a}, a, leg, b)
		leg = p("leg", 20, 31)
		checkMapSelection(t, []mapPassageCandidate{b, leg, a}, a, leg)
	})
	t.Run("deduplicate exact legs before pairing", func(t *testing.T) {
		x, y := p("x", 13, 36), p("y", 13, 36)
		y.Passage.StartedAt = y.Passage.StartedAt.In(time.FixedZone("east", 3600))
		checkMapSelection(t, []mapPassageCandidate{b, y, a, x}, x, b)
		y.Passage.FinishedAt = y.Passage.FinishedAt.Add(time.Microsecond)
		checkMapSelection(t, []mapPassageCandidate{b, y, a, x}, x, y)
	})
	t.Run("largest overlap then earliest", func(t *testing.T) {
		leg := p("leg", 13, 38)
		checkMapSelection(t, []mapPassageCandidate{b, leg, a}, a, leg)
		leg = p("leg", 13, 37)
		checkMapSelection(t, []mapPassageCandidate{b, leg, a}, leg, b)
		leg = p("leg", 11, 59)
		checkMapSelection(t, []mapPassageCandidate{c, leg, b, a}, a, leg, c)
	})
	t.Run("strongest pair first even when it prevents another match", func(t *testing.T) {
		x, y := p("x", 11, 19), p("y", 10, 39)
		checkMapSelection(t, []mapPassageCandidate{x, b, a, y}, y, x, b)
	})
	t.Run("retry after a stronger match", func(t *testing.T) {
		x, y := p("x", 11, 39), p("y", 10, 20)
		checkMapSelection(t, []mapPassageCandidate{x, b, a, y}, y, x)
	})
	t.Run("equal coverage uses stable recording ID", func(t *testing.T) {
		x, y := p("x", 10, 39), p("y", 10, 20)
		checkMapSelection(t, []mapPassageCandidate{b, y, a, x}, x, y, b)
	})
}

func TestSelectMapPassagesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, input := range [][]mapPassageCandidate{nil, {selectionPassage("main", 1, 2)}} {
		got, err := selectMapPassages(ctx, "main", input)
		if !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("canceled selection returned %v, %v", got, err)
		}
	}
}

// Compare the compact pairing against repeatedly picking the largest remaining
// intersection on small inputs. Only the combined recording is disjoint.
func TestMapPassagePairingAgainstExhaustiveSearch(t *testing.T) {
	rng := rand.New(rand.NewPCG(123, 456))
	for trial := range 500 {
		var parents, legs []*mapPassageCandidate
		end := 0
		for range 1 + rng.IntN(10) {
			start := end + rng.IntN(4)
			end = start + 1 + rng.IntN(8)
			p := selectionPassage("main", start, end)
			parents = append(parents, &p)
		}
		start := -2
		for i := range 1 + rng.IntN(10) {
			start += rng.IntN(5)
			p := selectionPassage(strconv.Itoa(i), start, start+1+rng.IntN(end+5))
			legs = append(legs, &p)
		}
		got, err := pairMapPassages(t.Context(), parents, legs)
		if err != nil {
			t.Fatal(err)
		}
		matched := make(map[*mapPassageCandidate]bool)
		for {
			var best time.Duration
			var first time.Time
			var parent, leg *mapPassageCandidate
			for _, p := range parents {
				for _, l := range legs {
					if matched[p] || matched[l] {
						continue
					}
					from, to := p.Passage.StartedAt, p.Passage.FinishedAt
					if l.Passage.StartedAt.After(from) {
						from = l.Passage.StartedAt
					}
					if l.Passage.FinishedAt.Before(to) {
						to = l.Passage.FinishedAt
					}
					d := to.Sub(from)
					if d > 0 && (d > best || d == best && from.Before(first)) {
						best, first, parent, leg = d, from, p, l
					}
				}
			}
			if parent == nil {
				break
			}
			matched[parent], matched[leg] = true, true
		}
		for _, p := range parents {
			if got[p] != matched[p] {
				t.Fatalf("trial %d: %s paired=%t, want %t", trial, p.Passage.OccurrenceHash, got[p], matched[p])
			}
		}
	}
}

// Every leg covers every parent. Materializing all pairs would need more
// than 16 million entries, even though only one parent should survive.
func TestSelectMapPassagesDenseCoverage(t *testing.T) {
	const count = 4096
	var input, want []mapPassageCandidate
	for i := range count {
		part := selectionPassage(strconv.Itoa(i), i, 4*count)
		want = append(want, part)
		input = append(input, part, selectionPassage("main", count+2*i, count+2*i+1))
	}
	last := selectionPassage("main", 3*count, 3*count+1)
	checkMapSelection(t, append(input, last), append(want, last)...)
}
