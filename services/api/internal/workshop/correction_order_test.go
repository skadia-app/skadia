package workshop

import (
	"encoding/json"
	"strconv"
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
