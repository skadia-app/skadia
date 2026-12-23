package workshop

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

// journal builds replayable entries for one account in entry order.
type journal struct {
	ops []Operation
}

func (j *journal) add(kind, part string, at time.Time, supersedes, data string) string {
	target := Target{PartTarget, part}
	if kind == "zone" {
		target = Target{"account", "owner"}
	}
	n := int64(len(j.ops) + 1)
	id := "op" + strconv.FormatInt(n, 10)
	j.ops = append(j.ops, Operation{ID: id, RequestID: "request" + id, Sequence: n, At: at, Kind: kind, Version: 1, Source: "manual",
		Target: target, Supersedes: supersedes, Data: json.RawMessage(data)})
	return id
}

func day(n int) time.Time { return time.Date(2026, 3, n, 0, 0, 0, 0, time.UTC) }

// A swap that a later swap follows can still be moved to an earlier day:
// the entries between are only complete once the correction is applied.
func TestCorrectedSwapBeforeLaterSwap(t *testing.T) {
	j := &journal{}
	j.add("move", "first", day(1), "", `{"moves":[{"partId":"first","gearId":"bike","slot":"chain"}]}`)
	swap := j.add("move", "second", day(10), "", `{"moves":[{"partId":"first"},{"partId":"second","gearId":"bike","slot":"chain"}]}`)
	j.add("move", "third", day(20), "", `{"moves":[{"partId":"second"},{"partId":"third","gearId":"bike","slot":"chain"}]}`)
	j.add("move", "second", day(5), swap, `{"moves":[{"partId":"first"},{"partId":"second","gearId":"bike","slot":"chain"}]}`)
	p, err := Replay(j.ops)
	if err != nil {
		t.Fatal(err)
	}
	want := []Span{
		{PartID: "first", GearID: "bike", Position: "chain", Start: day(1), End: day(5)},
		{PartID: "second", GearID: "bike", Position: "chain", Start: day(5), End: day(20)},
		{PartID: "third", GearID: "bike", Position: "chain", Start: day(20)},
	}
	if len(p.Timeline.Effective) != 3 || p.Timeline.Effective[0] != want[0] || p.Timeline.Effective[1] != want[1] || p.Timeline.Effective[2] != want[2] {
		t.Fatalf("mountings %+v", p.Timeline.Effective)
	}
}
