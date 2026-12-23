package database

import (
	"encoding/json"
	"testing"
	"time"
)

// An opening balance cannot be lower than the part of it that belongs to a
// mounting. A correction names that part, which can be corrected with it.
func TestWorkshopOpeningBelowItsShare(t *testing.T) {
	x := newWorkshopSwapTest(t)
	at := x.day(30)
	chain := workshopPartRef(x.second)
	entry := func(kind, supersedes, data string) WorkshopChange {
		return WorkshopChange{Kind: kind, At: at, Target: chain, Supersedes: supersedes, Data: json.RawMessage(data)}
	}
	opening := func(supersedes, metres string) WorkshopChange {
		return entry("opening", supersedes, `{"balances":{"distance_m":`+metres+`,"moving_time_s":7200}}`)
	}
	share := func(supersedes, metres string) WorkshopChange {
		return entry("share", supersedes, `{"since":"`+x.day(20).Format(time.RFC3339Nano)+`","balances":{"distance_m":`+metres+`}}`)
	}
	ids := x.commit(x.request(opening("", "1000000"), share("", "800000")).Changes...).OperationIDs
	target := x.preview(x.request(share(ids[1], "700000"))).Operations[0].Target
	requireDependentIssue(t, x.db, x.owner, x.request(opening(ids[0], "500000")), ids[1], "share", at, target)

	for name, r := range map[string]WorkshopRequest{
		"equal to the share":       x.request(opening(ids[0], "800000")),
		"share corrected with it":  x.request(opening(ids[0], "500000"), share(ids[1], "400000")),
		"share cancelled with it":  x.request(opening(ids[0], "500000"), entry("cancel", ids[1], `{}`)),
		"other change of the part": x.request(entry("edit", "", `{"identity":{"typeKey":"bike.chain","name":"Renamed"}}`)),
	} {
		if blocking := x.preview(r).blocking(); len(blocking) != 0 {
			t.Errorf("%s: %+v", name, blocking)
		}
	}
	if blocking := x.preview(x.request(share(ids[1], "1000001"))).blocking(); len(blocking) != 1 || blocking[0].Code != "dependentOperation" {
		t.Errorf("share above its opening: %+v", blocking)
	}
}
