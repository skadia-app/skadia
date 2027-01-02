package workshop

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// An old tyre without a position, and a wheel that comes to the bike before
// or after the tyre, only for a time or on the way to another bike.
func TestPlaceOccupantsOverTime(t *testing.T) {
	vague := Move{PartID: "tyre-a", GearID: "bike"}
	front := func(gear string) Move { return Move{PartID: "wheel-f", GearID: gear, Slot: "wheel_front"} }
	stored := Move{PartID: "wheel-f"}
	for _, tc := range []struct {
		name  string
		steps map[int]Move
		want  bool
	}{
		{"wheel before the day", map[int]Move{1: vague, 2: front("bike")}, true},
		{"wheel after the day", map[int]Move{1: vague, 5: front("bike")}, true},
		{"tyre after the day", map[int]Move{1: front("bike"), 5: vague}, true},
		{"both after the day", map[int]Move{5: vague, 7: front("bike")}, true},
		{"wheel moves on", map[int]Move{1: front("other"), 5: vague, 7: front("bike"), 8: front("other")}, true},
		{"wheel left before the day", map[int]Move{1: vague, 2: front("bike"), 3: stored}, false},
		{"other bike", map[int]Move{1: vague, 5: front("other")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p := replayDays(t, tc.steps)
			if got := occupantsAt(r, p, MountPlace{Holder: Target{PartTarget, "wheel-f"}, Slot: "tire"}, 3); slices.Contains(got, "tyre-a") != tc.want {
				t.Fatalf("occupants %v", got)
			}
		})
	}
}

// replayDays mounts unused tyres and wheels of two bikes, one step a day.
func replayDays(t *testing.T, steps map[int]Move) (catalog.Registry, Projection) {
	t.Helper()
	r, start := placesFixture(false, Move{PartID: "wheel-f"}, Move{PartID: "wheel-r"}, Move{PartID: "tyre-a"}, Move{PartID: "tyre-b"})
	other := start.Definitions[0]
	other.Target.ID = "other"
	start.Definitions, start.Moves = append(start.Definitions, other), nil
	changes := []AssemblyChange{start}
	for n := range 12 {
		if m, ok := steps[n]; ok {
			changes = append(changes, AssemblyChange{ID: fmt.Sprint("step", n), At: day(n), Order: 1, Moves: []Move{m}})
		}
	}
	p := Projection{Definitions: map[Target]AssemblyDefinition{}}
	h, err := replayAssemblies(r, r, changes, p.Definitions, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.Timeline, p.Lifecycle = h.Timeline, h.Lifecycle
	return r, p
}

func occupantsAt(r catalog.Registry, p Projection, place MountPlace, from int) []string {
	var out []string
	for _, o := range p.PlaceOccupants(r, place, newPart("bike.tire"), day(from)) {
		out = append(out, o.PartID)
	}
	return out
}

// rollingPlaces names every place a tyre can be in with these mounts: its
// wheel, and the front or the rear of a bike. Records that leave a position
// open leave both.
func rollingPlaces(state map[string]Move, tyre Move) []string {
	ends := func(slot string) []string {
		switch {
		case strings.HasSuffix(slot, "_front"):
			return []string{"front"}
		case strings.HasSuffix(slot, "_rear"):
			return []string{"rear"}
		}
		return []string{"front", "rear"}
	}
	var out []string
	bike, slot := tyre.GearID, tyre.Slot
	if tyre.ParentID != "" {
		out = append(out, tyre.ParentID)
		bike, slot = state[tyre.ParentID].GearID, state[tyre.ParentID].Slot
	}
	if bike != "" {
		for _, end := range ends(slot) {
			out = append(out, bike+" "+end)
		}
	}
	return out
}

// Random histories are compared day by day: every tyre that can have been in
// the place of a new one on any day must be among the occupants.
func TestPlaceOccupantsFindEveryEncounter(t *testing.T) {
	const from = 4
	random := rand.New(rand.NewPCG(20270102, 1))
	pick := func(list ...string) string { return list[random.IntN(len(list))] }
	encounters, quiet := 0, 0
	for run := range 3000 {
		steps, last := map[int]Move{}, map[string]Move{}
		for n := 2; n < 10; n++ {
			m := Move{PartID: pick("wheel-f", "wheel-r", "tyre-a", "tyre-b")}
			switch where := pick("bike", "other", "wheel", "stored"); {
			case where == "stored":
			case where != "wheel" && strings.HasPrefix(m.PartID, "wheel"):
				m.GearID, m.Slot = where, pick("wheel_front", "wheel_rear", "")
			case where != "wheel":
				m.GearID, m.Slot = where, pick("tire_front", "tire_rear", "")
			case strings.HasPrefix(m.PartID, "tyre"):
				m.ParentID, m.Slot = pick("wheel-f", "wheel-r"), pick("tire", "")
			}
			// Two wheels, or two tyres, are never in the same named place.
			other := last[map[string]string{"wheel-f": "wheel-r", "wheel-r": "wheel-f", "tyre-a": "tyre-b", "tyre-b": "tyre-a"}[m.PartID]]
			if m.Slot != "" && m.GearID == other.GearID && m.ParentID == other.ParentID && m.Slot == other.Slot {
				m = Move{PartID: m.PartID}
			}
			steps[n], last[m.PartID] = m, m
		}
		next := Move{PartID: "new"}
		if pick("bike", "wheel") == "bike" {
			next.GearID, next.Slot = "bike", pick("tire_front", "tire_rear")
		} else {
			next.ParentID, next.Slot = pick("wheel-f", "wheel-r"), "tire"
		}
		state, met := map[string]Move{}, map[string]int{}
		for n := 1; n < 12; n++ {
			if m, ok := steps[n]; ok {
				state[m.PartID] = m
			}
			if n < from {
				continue
			}
			mine := rollingPlaces(state, next)
			for _, tyre := range []string{"tyre-a", "tyre-b"} {
				if met[tyre] == 0 && slices.ContainsFunc(rollingPlaces(state, state[tyre]), func(at string) bool { return slices.Contains(mine, at) }) {
					met[tyre] = n
				}
			}
		}
		r, p := replayDays(t, steps)
		place := p.PlaceOf(r, DirectSpan{PartID: "new", GearID: next.GearID, ParentID: next.ParentID, Slot: next.Slot, Start: day(from)})
		got := occupantsAt(r, p, place, from)
		for tyre, n := range met {
			if encounters++; !slices.Contains(got, tyre) {
				t.Fatalf("run %d: %s is in the place of %+v on day %d, but not among %v\n%+v", run, tyre, next, n, got, steps)
			}
		}
		if len(got) == 0 {
			quiet++
		}
	}
	// Neither side of the comparison is empty.
	if encounters < 500 || quiet < 300 {
		t.Fatalf("%d encounters, %d quiet histories", encounters, quiet)
	}
}
