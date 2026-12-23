package workshop

import (
	"testing"
	"time"
)

// Suspected duplicates share a calendar day in the workshop zone, not in
// UTC. The pairing keeps the zone of the confirmation, so a later change
// of the workshop zone does not reopen the merge.
func TestMergePairsServicesByWorkshopDay(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	account := Target{"account", "me"}
	bike, source, primary := Target{GearTarget, "bike"}, Target{PartTarget, "chain-a"}, Target{PartTarget, "chain-b"}
	service := func(seq int64, id string, target Target, at time.Time) Operation {
		return mergeTestOp(t, seq, id, at, "service", target, Effects{Service: &ServiceChange{Event: &ServiceWork{Description: "Clean"}}})
	}
	// 00:30 local is still the previous day in UTC.
	early, late := time.Date(2026, 4, 1, 0, 30, 0, 0, berlin), time.Date(2026, 4, 1, 10, 0, 0, 0, berlin)
	history := []Operation{
		mergeTestOp(t, 1, "zone", t0, "zone", account, Effects{Zone: "Europe/Berlin"}),
		mergeTestOp(t, 2, "bike", t0, "create", bike, mergeTestIdentity(bike, "bike.road")),
		mergeTestOp(t, 3, "chain-a", t0, "create", source, mergeTestIdentity(source, "bike.chain")),
		mergeTestOp(t, 4, "chain-b", t0, "create", primary, mergeTestIdentity(primary, "bike.chain")),
		service(5, "service-a", source, early),
		service(6, "service-b", primary, late),
	}
	before, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	m := Merge{PrimaryID: primary.ID}
	if _, issues := m.MergeEvents(source, before.Services.ConversionEvents(before.Costs)); len(issues) != 1 || issues[0].Code != "conversionDuplicateEvent" {
		t.Fatalf("same local day not suspected: %+v", issues)
	}
	m.EventChoices = []ConversionChoice{{Source: LegacyReference{"operation", "service-a"}, Target: LegacyReference{"operation", "service-b"}, Decision: "same"}}
	history = append(history, mergeTestOp(t, 7, "merge", late.Add(time.Hour), "merge", source, Effects{Merge: &m}))
	history = append(history, mergeTestOp(t, 8, "utc", late.Add(2*time.Hour), "zone", account, Effects{Zone: "UTC"}))
	p, err := Replay(history)
	if err != nil {
		t.Fatalf("zone change reopened the merge: %v", err)
	}
	if len(p.Services.Events) != 1 || p.Services.Events[0].ID != "service-b" {
		t.Fatalf("services %+v", p.Services.Events)
	}
}
