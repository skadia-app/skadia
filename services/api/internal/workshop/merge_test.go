package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func mergeTestOp(t *testing.T, seq int64, id string, at time.Time, kind string, target Target, e Effects) Operation {
	t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return Operation{ID: id, RequestID: id, Sequence: seq, At: at, Kind: kind, Target: target, Data: data, Source: "manual", Version: 1}
}

func mergeTestIdentity(target Target, typeKey string) Effects {
	return Effects{Identity: &Identity{Name: target.ID, TypeKey: typeKey, Condition: "used",
		Definition: AssemblyDefinition{Target: target, TypeKey: typeKey}}}
}

// Two records of one chain with openings of 300 and 320 km at the same
// instant and the same 40 EUR service on both. After choosing 320 km and
// pairing the service, 30 km more give one chain with 350 km and one charge.
func TestMergePartsWithOpeningChoiceAndPairedService(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	bike, source, primary := Target{GearTarget, "bike"}, Target{PartTarget, "chain-a"}, Target{PartTarget, "chain-b"}
	history := []Operation{
		mergeTestOp(t, 1, "bike", t0.Add(-time.Hour), "create", bike, mergeTestIdentity(bike, "bike.road")),
		mergeTestOp(t, 2, "chain-a", t0.Add(-time.Hour), "create", source, mergeTestIdentity(source, "bike.chain")),
		mergeTestOp(t, 3, "chain-b", t0.Add(-time.Hour), "create", primary, mergeTestIdentity(primary, "bike.chain")),
		mergeTestOp(t, 4, "open-a", t0, "opening", source, Effects{Balances: map[Metric]float64{DistanceM: 300000}}),
		mergeTestOp(t, 5, "open-b", t0, "opening", primary, Effects{Balances: map[Metric]float64{DistanceM: 320000}}),
		mergeTestOp(t, 6, "mount", t0, "move", primary, Effects{Moves: []Move{{PartID: primary.ID, GearID: bike.ID, Slot: "chain"}}}),
	}
	service := func(seq int64, id string, target Target) Operation {
		return mergeTestOp(t, seq, id, t0.Add(time.Hour), "service", target, Effects{Service: &ServiceChange{Event: &ServiceWork{Description: "Clean"}}})
	}
	charge := func(seq int64, id, serviceID string, target Target) Operation {
		return mergeTestOp(t, seq, id, t0.Add(time.Hour), "cost", target, Effects{Cost: &CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, Amount: "40", Currency: "EUR", Storage: true, ServiceID: serviceID}}})
	}
	history = append(history, service(7, "service-a", source), charge(8, "cost-a", "service-a", source),
		service(9, "service-b", primary), charge(10, "cost-b", "service-b", primary))
	merge := func(m Merge) Operation {
		return mergeTestOp(t, 11, "merge", t0.Add(2*time.Hour), "merge", source, Effects{Merge: &m})
	}
	pair := ConversionChoice{Source: LegacyReference{"operation", "service-a"}, Target: LegacyReference{"operation", "service-b"}, Decision: "same"}
	before, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	if got := OpeningChoicesNeeded(before, source, primary); !slices.Equal(got, []Metric{DistanceM}) {
		t.Fatalf("opening choices %v", got)
	}
	m := Merge{PrimaryID: primary.ID}
	if _, issues := m.MergeEvents(source, before.Services.ConversionEvents(before.Costs)); len(issues) != 1 || issues[0].Code != "conversionDuplicateEvent" {
		t.Fatalf("missing suspected duplicate: %+v", issues)
	}
	for _, incomplete := range []Merge{
		{PrimaryID: primary.ID, EventChoices: []ConversionChoice{pair}},
		{PrimaryID: primary.ID, OpeningChoices: map[Metric]string{DistanceM: "primary"}},
	} {
		if _, err := Replay(append(slices.Clone(history), merge(incomplete))); err == nil {
			t.Fatalf("replayed merge without decisions %+v", incomplete)
		}
	}
	m = Merge{PrimaryID: primary.ID, OpeningChoices: map[Metric]string{DistanceM: "primary"}, EventChoices: []ConversionChoice{pair}}
	history = append(history, merge(m))
	p, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	if p.Merges[source] != primary || p.Openings[source] != nil || p.Openings[primary][DistanceM].Value != 320000 {
		t.Fatalf("openings %+v", p.Openings)
	}
	var services []string
	for _, e := range p.Services.Events {
		services = append(services, e.Target.ID+":"+e.ID)
	}
	if !slices.Equal(services, []string{"chain-b:service-b"}) || len(p.Costs.active) != 1 {
		t.Fatalf("services %v postings %+v", services, p.Costs.active)
	}
	for _, posting := range p.Costs.active {
		if posting.Target != primary || posting.Amount != "40" || !slices.Equal(posting.SourceIDs, []string{"cost-a", "cost-b"}) && len(posting.SourceIDs) > 0 {
			t.Fatalf("posting %+v", posting)
		}
	}
	rows := []Assignment{{GearID: bike.ID, ActivityID: "ride", StartedAt: t0.Add(3 * time.Hour), DistanceM: new(30000.)}}
	uses, err := ResolveUsage(rows, p.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := NewUsageIndex(uses, time.UTC).Counters(CounterQuery{Target: primary, Mode: Lifetime, Openings: p.Openings[primary]})
	if err != nil || counts[DistanceM].Value != 350000 {
		t.Fatalf("counters %+v %v", counts, err)
	}

	// Later work on the primary never revisits the confirmed merge.
	later := []Operation{
		mergeTestOp(t, 12, "later-service", t0.Add(3*time.Hour), "service", primary, Effects{Service: &ServiceChange{Event: &ServiceWork{Description: "Wax"}}}),
		mergeTestOp(t, 13, "later-opening", t0.Add(3*time.Hour), "share", primary, Effects{Since: t0.Add(-time.Minute), Balances: map[Metric]float64{DistanceM: 1}}),
	}
	if _, err := Replay(append(slices.Clone(history), later[0])); err != nil {
		t.Fatalf("later service on primary: %v", err)
	}
	for _, bad := range []Operation{
		mergeTestOp(t, 12, "late", t0.Add(3*time.Hour), "service", source, Effects{Service: &ServiceChange{Event: &ServiceWork{Description: "Wax"}}}),
		mergeTestOp(t, 12, "late", t0.Add(3*time.Hour), "move", primary, Effects{Moves: []Move{{PartID: primary.ID}, {PartID: source.ID, GearID: bike.ID, Slot: "chain"}}}),
		mergeTestOp(t, 12, "late", t0.Add(3*time.Hour), "merge", primary, Effects{Merge: &Merge{PrimaryID: "chain-c"}}),
	} {
		if _, err := Replay(append(slices.Clone(history), bad)); err == nil {
			t.Fatalf("accepted %s after merge", bad.Kind)
		}
	}
}

// The mounting history of a merged part moves to the primary unchanged.
func TestMergePartsKeepsMountingHistory(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	bike, source, primary := Target{GearTarget, "bike"}, Target{PartTarget, "x"}, Target{PartTarget, "y"}
	history := []Operation{
		mergeTestOp(t, 1, "bike", t0.Add(-time.Hour), "create", bike, mergeTestIdentity(bike, "bike.road")),
		mergeTestOp(t, 2, "x", t0.Add(-time.Hour), "create", source, mergeTestIdentity(source, "bike.chain")),
		mergeTestOp(t, 3, "y", t0.Add(-time.Hour), "create", primary, mergeTestIdentity(primary, "bike.chain")),
		mergeTestOp(t, 4, "mount-x", t0, "move", source, Effects{Moves: []Move{{PartID: source.ID, GearID: bike.ID, Slot: "chain", Exclusive: true}}}),
		mergeTestOp(t, 5, "store-x", t0.Add(time.Hour), "move", source, Effects{Moves: []Move{{PartID: source.ID}}}),
		mergeTestOp(t, 6, "mount-y", t0.Add(2*time.Hour), "move", primary, Effects{Moves: []Move{{PartID: primary.ID, GearID: bike.ID, Slot: "chain", Exclusive: true}}}),
	}
	merge := mergeTestOp(t, 7, "merge", t0.Add(3*time.Hour), "merge", source, Effects{Merge: &Merge{PrimaryID: primary.ID}})
	// A recorded swap of one record for the other contradicts their identity
	// and needs an explicit correction first.
	swap := slices.Clone(history[:4])
	swap = append(swap, mergeTestOp(t, 5, "swap", t0.Add(time.Hour), "move", primary, Effects{Moves: []Move{{PartID: source.ID}, {PartID: primary.ID, GearID: bike.ID, Slot: "chain", Exclusive: true}}}))
	if _, err := Replay(swap); err != nil {
		t.Fatal(err)
	}
	if _, err := Replay(append(swap, merge)); err == nil {
		t.Fatal("merged a part with its own replacement")
	}
	before, err := Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Replay(append(history, merge))
	if err != nil {
		t.Fatal(err)
	}
	var want []DirectSpan
	for _, span := range before.Timeline.Direct {
		want = append(want, RenameMerged(span, source, primary))
	}
	if len(p.Timeline.Direct) != 2 || !slices.Equal(p.Timeline.Direct, want) {
		t.Fatalf("mounts\n got %+v\nwant %+v", p.Timeline.Direct, want)
	}
}
