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

func TestWorkshopPreviewShareAccountsForEarlierRides(t *testing.T) {
	x := newWorkshopSwapTest(t)
	// The second chain has four 30 km rides before the service and one
	// at the service instant, all covered by the 150 km opening.
	at := x.day(30)
	since := x.day(29).Add(8 * time.Hour).Format(time.RFC3339Nano)
	chain := workshopPartRef(x.second)
	opening := WorkshopChange{Kind: "opening", At: at, Target: chain, Data: json.RawMessage(`{"balances":{"distance_m":150000}}`)}
	share := func(metres string) WorkshopChange {
		return WorkshopChange{Kind: "share", At: at, Target: chain, Data: json.RawMessage(`{"since":"` + since + `","balances":{"distance_m":` + metres + `}}`)}
	}
	r := x.request(opening, share("50000"))
	p := x.preview(r)
	requireDependentIssue(t, x.db, x.owner, r, p.Operations[1].ID, "share", at, workshopPart(x.second))
	x.commit(x.request(opening, share("30000")).Changes...)

	// Later evidence can contradict a stored share. The history must still
	// load and an unrelated opening on the same part must remain possible.
	id := insertActivityForUsageTest(t, x.db, x.owner, x.bike, 1000, 60, 90, 0, 0)
	x.run(`UPDATE activities SET started_at=$2 WHERE id=$1`, id, x.day(22))
	if _, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{Part: x.second}); err != nil {
		t.Fatal(err)
	}
	opening.Data = json.RawMessage(`{"balances":{"moving_time_s":20000}}`)
	x.commit(opening)
}

func TestWorkshopCorrectOneShareMetric(t *testing.T) {
	x := newWorkshopSwapTest(t)
	at, since := x.day(30), x.day(29)
	// The field shows the 3,601 seconds since service as one hour.
	x.run(`UPDATE activities SET moving_time_s=3601 WHERE user_id=$1 AND started_at >= $2 AND started_at < $3`, x.owner, since, at)
	chain := workshopPartRef(x.second)
	opening := WorkshopChange{Kind: "opening", At: at, Target: chain, Data: json.RawMessage(`{"balances":{"distance_m":150000,"moving_time_s":22000}}`)}
	share := func(supersedes, distance, seconds string) WorkshopChange {
		return WorkshopChange{Kind: "share", At: at, Target: chain, Supersedes: supersedes, Data: json.RawMessage(`{"since":"` + since.Format(time.RFC3339) + `","balances":{"distance_m":` + distance + `,"moving_time_s":` + seconds + `}}`)}
	}
	ids := x.commit(x.request(opening, share("", "30000", "3600")).Changes...).OperationIDs
	id := insertActivityForUsageTest(t, x.db, x.owner, x.bike, 1000, 60, 90, 0, 0)
	x.run(`UPDATE activities SET started_at=$2 WHERE id=$1`, id, x.day(22))
	opening.Supersedes = ids[0]
	opening.Data = json.RawMessage(`{"balances":{"distance_m":150000,"moving_time_s":23000}}`)
	for _, r := range []WorkshopRequest{x.request(opening), x.request(share(ids[1], "30000", "3700"))} {
		if issues := x.preview(r).blocking(); len(issues) != 0 {
			t.Errorf("unchanged distance blocks time correction: %+v", issues)
		}
	}
	for _, change := range []WorkshopChange{share(ids[1], "31000", "3700"), share(ids[1], "30000", "3500")} {
		if issues := x.preview(x.request(change)).blocking(); len(issues) != 1 || issues[0].Code != "dependentOperation" {
			t.Errorf("contradictory correction: %+v", issues)
		}
	}
}
