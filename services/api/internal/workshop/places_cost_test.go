package workshop

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"
)

// swapHistory records n swaps on five bikes: mostly chains, and now and then
// a wheel that takes its tire along or a new tire in a wheel. The entries
// come in order of effect, shuffled or latest first.
func swapHistory(n int, entered string) []Operation {
	const bikes = 5
	chain, wheel, tire := map[int]string{}, map[int]string{}, map[string]string{}
	list := make([][]string, n)
	for i := range list {
		bike, part := i%bikes, fmt.Sprintf("part%d", i)
		swap := func(old, mount string) {
			if old != "" {
				list[i] = append(list[i], `{"partId":"`+old+`"}`)
			}
			list[i] = append(list[i], mount)
		}
		switch on := wheel[bike]; {
		case i/bikes%6 == 1:
			swap(on, fmt.Sprintf(`{"partId":%q,"gearId":"bike%d","slot":"wheel"}`, part, bike))
			wheel[bike] = part
		case i/bikes%6 == 3 && on != "":
			swap(tire[on], fmt.Sprintf(`{"partId":%q,"parentId":%q,"slot":"tire","positions":{"wheel":"wheel-tire"}}`, part, on))
			tire[on] = part
		default:
			swap(chain[bike], fmt.Sprintf(`{"partId":%q,"gearId":"bike%d","slot":"chain"}`, part, bike))
			chain[bike] = part
		}
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	switch entered {
	case "random":
		rand.New(rand.NewSource(1)).Shuffle(n, func(i, j int) { order[i], order[j] = order[j], order[i] })
	case "reversed":
		slices.Reverse(order)
	}
	j := &journal{}
	for _, i := range order {
		j.add("move", fmt.Sprintf("part%d", i), day(1).Add(time.Duration(i)*time.Hour), "", moves(list[i]...))
	}
	return j.ops
}

func BenchmarkReplayBackdated(b *testing.B) {
	for _, entered := range []string{"ordered", "random", "reversed"} {
		for _, n := range []int{100, 400, 800, 3000} {
			history := swapHistory(n, entered)
			b.Run(fmt.Sprintf("%s/%d", entered, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := Replay(history); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// Late entries must not replay the history once each. Allocations count the
// work independently of the machine: 400 entries take well under half a
// million in any order, and over 20 million with a replay per late entry.
func TestReplayCostOfBackdatedEntries(t *testing.T) {
	for _, entered := range []string{"ordered", "random", "reversed"} {
		history := swapHistory(400, entered)
		var err error
		if n := testing.AllocsPerRun(1, func() { _, err = Replay(history) }); err != nil || n > 1e6 {
			t.Errorf("%s: %.0f allocations, %v", entered, n, err)
		}
	}
}
