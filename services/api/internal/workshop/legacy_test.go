package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func legacyAt(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
func legacyItem(id, gear, slot string) LegacyItem {
	kind := PartTarget
	if gear == "" {
		kind = GearTarget
	}
	return LegacyItem{Target: Target{kind, id}, GearID: gear, Slot: slot, State: "active", Review: "none"}
}
func legacyReport(t *testing.T, e LegacyEvidence, rows ...Assignment) (LegacyReport, Timeline) {
	t.Helper()
	report, err := ReconcileLegacy(legacyAt(10), e, rows)
	if err != nil {
		t.Fatal(err)
	}
	timeline, err := BuildTimeline(report.Baseline)
	if err != nil {
		t.Fatal(err)
	}
	return report, timeline
}
func hasLegacyConflict(r LegacyReport, code string) bool {
	return slices.ContainsFunc(r.Conflicts, func(c LegacyConflict) bool { return c.Code == code })
}

func TestLegacyCurrentFactsAndSingleOpening(t *testing.T) {
	tire := legacyItem("t", "bike", "front")
	tire.Values = map[Metric]*float64{DistanceM: new(240000.0), ElevationGainM: nil}
	ambiguous := legacyItem("a", "bike", "")
	proposal := legacyItem("p", "bike", "rear")
	proposal.Review = "pending_review"
	e := LegacyEvidence{Items: []LegacyItem{legacyItem("bike", "", ""), tire, ambiguous, proposal}}
	before := Assignment{GearID: "bike", ActivityID: "old", StartedAt: legacyAt(1), DistanceM: new(30000.0)}
	after := Assignment{GearID: "bike", ActivityID: "new", StartedAt: legacyAt(10), DistanceM: new(10000.0)}
	r, tl := legacyReport(t, e, before, after)
	if len(tl.Effective) != 1 || tl.Effective[0].PartID != "t" || !tl.Effective[0].Start.Equal(legacyAt(10)) || !hasLegacyConflict(r, "unconfirmed_mount") || !hasLegacyConflict(r, "unconfirmed_item") {
		t.Fatalf("unexpected mounts %+v, conflicts %+v", tl, r.Conflicts)
	}
	for _, s := range r.Statuses {
		if s.Target.ID == "p" || !s.At.Equal(legacyAt(10)) {
			t.Fatalf("invented status %+v", s)
		}
	}
	if len(r.Openings) != 1 || !r.Openings[0].Estimated || r.Openings[0].Metric != DistanceM {
		t.Fatalf("openings %+v", r.Openings)
	}
	uses, err := ResolveUsage([]Assignment{before, after}, tl.Effective)
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewUsageIndex(uses, time.UTC).Counters(CounterQuery{Target: tire.Target, Mode: Lifetime, Openings: map[Metric]Opening{DistanceM: r.Openings[0].Opening}})
	if err != nil || c[DistanceM].Value != 250000 {
		t.Fatalf("counters %v %v", c, err)
	}
}

func TestLegacyReconcileTransfersAndSwaps(t *testing.T) {
	a, b := legacyItem("a", "", ""), legacyItem("b", "", "")
	old := legacyItem("old", "b", "")
	old.State = "retired"
	old.Retired = new(true)
	old.Values = map[Metric]*float64{DistanceM: new(5.0), Uses: new(1.0)}
	next := legacyItem("next", "b", "")
	e := LegacyEvidence{Items: []LegacyItem{old, next, a, b},
		Locations: []LegacyLocation{
			{ID: "1", PartID: "old", GearID: "a", Start: legacyAt(1), End: legacyAt(2)},
			{ID: "2", PartID: "old", GearID: "b", Start: legacyAt(2)},
			{ID: "3", PartID: "next", GearID: "b", Start: legacyAt(3)},
		},
		Swaps: []LegacySwap{{ID: "s", GearID: "b", OldPartID: "old", NewPartID: "next", Slot: "front", At: legacyAt(3)}}}
	activity := Assignment{ActivityID: "ride", GearID: "a", StartedAt: legacyAt(1), DistanceM: new(5.0)}
	r, tl := legacyReport(t, e, activity, activity)
	if len(tl.Effective) != 3 || tl.Effective[1].PartID != "old" || tl.Effective[1].Position != "front" || !tl.Effective[1].End.Equal(legacyAt(3)) || tl.Effective[2].Position != "front" || len(r.Openings) != 0 {
		t.Fatalf("unexpected %+v, %+v, %+v", tl, r.Openings, r.Conflicts)
	}
	if r.Before.Assignments != 3 || r.Before.Swaps != 1 || r.After.Assignments != 3 {
		t.Fatalf("unreconciled %+v", r)
	}
	first, _ := json.Marshal(r)
	slices.Reverse(e.Items)
	slices.Reverse(e.Locations)
	again, _ := legacyReport(t, e, activity, activity)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatal("report changes with input order")
	}
}

func TestLegacyIncompleteAndContradictoryEvidence(t *testing.T) {
	part := legacyItem("p", "g", "")
	part.Values = map[Metric]*float64{DistanceM: new(3.0)}
	e := LegacyEvidence{Items: []LegacyItem{legacyItem("g", "", ""), part},
		Locations: []LegacyLocation{
			{ID: "a", PartID: "p", GearID: "g", Start: legacyAt(1), End: legacyAt(2)},
			{ID: "b", PartID: "p", GearID: "g", Start: legacyAt(1), End: legacyAt(2)},
			{ID: "c", PartID: "p", GearID: "g", Start: legacyAt(4), End: legacyAt(6)},
			{ID: "d", PartID: "p", GearID: "g", Start: legacyAt(5), End: legacyAt(7)},
		},
		Swaps: []LegacySwap{{ID: "s", GearID: "g", NewPartID: "p", Slot: "rear", At: legacyAt(8)}}}
	r, tl := legacyReport(t, e, Assignment{ActivityID: "ride", GearID: "g", StartedAt: legacyAt(1), DistanceM: new(5.0)})
	for _, code := range []string{"duplicate_location", "overlap", "missing_counterpart", "balance_conflict"} {
		if !hasLegacyConflict(r, code) {
			t.Errorf("missing %s in %+v", code, r.Conflicts)
		}
	}
	if len(tl.Effective) != 2 || !tl.Effective[0].Start.Equal(legacyAt(1)) || !tl.Effective[1].Start.Equal(legacyAt(8)) {
		t.Fatalf("lost confirmed evidence %+v", tl)
	}
}

func TestLegacyStoredAssemblyAndConflictingCurrentPositions(t *testing.T) {
	root := legacyItem("wheel", "g", "front")
	root.State = "stored"
	child := legacyItem("tire", "g", "rubber")
	child.ParentID = "wheel"
	cycle := legacyItem("cycle", "g", "")
	cycle.ParentID = "cycle"
	e := LegacyEvidence{Items: []LegacyItem{legacyItem("g", "", ""), root, child, cycle, legacyItem("a", "g", "rear"), legacyItem("b", "g", "rear")}}
	r, tl := legacyReport(t, e)
	if len(tl.Effective) != 0 || len(tl.Direct) != 1 || tl.Direct[0].ParentID != "wheel" || !hasLegacyConflict(r, "slot_conflict") || !hasLegacyConflict(r, "parent_cycle") {
		t.Fatalf("unexpected %+v, %+v", tl, r.Conflicts)
	}
}

func TestLegacySharedParentAndRepeatedFacts(t *testing.T) {
	a, b, c, d, e := legacyItem("a", "g", "axle"), legacyItem("b", "g", "left"), legacyItem("c", "g", "right"), legacyItem("d", "g", "drive"), legacyItem("e", "g", "rear")
	a.ParentID, b.ParentID, c.ParentID = "d", "a", "a"
	r, tl := legacyReport(t, LegacyEvidence{Items: []LegacyItem{a, b, c, d, e, legacyItem("g", "", "")},
		Locations: []LegacyLocation{{ID: "a", PartID: "e", GearID: "g", Start: legacyAt(2)}, {ID: "b", PartID: "e", GearID: "g", Start: legacyAt(2)}}})
	if len(tl.Effective) != 6 || hasLegacyConflict(r, "parent_cycle") || !hasLegacyConflict(r, "duplicate_location") {
		t.Fatalf("shared parent or duplicate lost %+v, %+v", tl, r.Conflicts)
	}
}

func TestLegacyRetirementAndSubsequentTransfer(t *testing.T) {
	old := legacyItem("p", "a", "drive")
	old.State = "retired"
	old.Retired = new(true)
	old.RemovedAt = legacyAt(3)
	next := legacyItem("q", "b", "")
	evidence := LegacyEvidence{Items: []LegacyItem{legacyItem("a", "", ""), legacyItem("b", "", ""), old, next},
		Locations: []LegacyLocation{{ID: "n", PartID: "q", GearID: "b", Start: legacyAt(5)}},
		Swaps:     []LegacySwap{{ID: "1", GearID: "a", Slot: "drive", OldPartID: "p", NewPartID: "q", At: legacyAt(3)}, {ID: "2", GearID: "a", Slot: "drive", OldPartID: "p", NewPartID: "q", At: legacyAt(3)}}}
	r, tl := legacyReport(t, evidence)
	if len(tl.Effective) != 1 || tl.Effective[0].GearID != "b" || !hasLegacyConflict(r, "missing_predecessor_start") || !hasLegacyConflict(r, "duplicate_swap") {
		t.Fatalf("unsafe inference or transfer lost %+v %+v", tl, r.Conflicts)
	}
	if !slices.ContainsFunc(r.Statuses, func(s LegacyStatus) bool {
		return s.Target == old.Target && s.At.Equal(legacyAt(3)) && s.State == "retired"
	}) {
		t.Fatalf("missing retirement %+v", r.Statuses)
	}
}

func TestLegacyFutureRemovalAndAmbiguousSwaps(t *testing.T) {
	future := legacyItem("a", "g", "left")
	future.InstalledAt = legacyAt(2)
	future.RemovedAt = legacyAt(15)
	next := legacyItem("new", "g", "rear")
	e := LegacyEvidence{Items: []LegacyItem{legacyItem("g", "", ""), future, next},
		Swaps: []LegacySwap{{ID: "a", GearID: "g", OldPartID: "x", NewPartID: "new", Slot: "rear", At: legacyAt(7)},
			{ID: "b", GearID: "g", OldPartID: "y", NewPartID: "new", Slot: "rear", At: legacyAt(7)}}}
	r, tl := legacyReport(t, e)
	if len(tl.Effective) != 0 || !hasLegacyConflict(r, "swap_conflict") || !hasLegacyConflict(r, "status_conflict") {
		t.Fatalf("unresolved facts became mounts %+v, %+v", tl, r.Conflicts)
	}
}

func TestLegacyRetiredGearAssignedActivity(t *testing.T) {
	gear := legacyItem("g", "", "")
	gear.State = "retired"
	gear.Retired = new(true)
	gear.RetiredAt = legacyAt(2)
	r, _ := legacyReport(t, LegacyEvidence{Items: []LegacyItem{gear}}, Assignment{GearID: "g", ActivityID: "ride", StartedAt: legacyAt(2), DistanceM: new(10.0)})
	if r.After.GearUsage[DistanceM] != 10 || !hasLegacyConflict(r, "activity_status_conflict") {
		t.Fatalf("missing conflict or counted activity %+v", r)
	}
}

// A fill cannot leave its assembly. Its dated location therefore lies in
// its current parent from the start, while another child only proves the
// root until the takeover. Without a known parent the fill stays a root.
func TestLegacyFillFollowsItsAssembly(t *testing.T) {
	wheel := legacyItem("wheel", "bike", "wheel_front")
	wheel.InstalledAt = legacyAt(1)
	tire := legacyItem("tire", "bike", "tire")
	tire.ParentID, tire.InstalledAt = "wheel", legacyAt(1)
	fill := legacyItem("fill", "bike", "sealant")
	fill.ParentID, fill.InstalledAt = "wheel", legacyAt(3)
	loose := legacyItem("loose", "bike", "sealant_rear")
	loose.InstalledAt = legacyAt(4)
	e := LegacyEvidence{Items: []LegacyItem{legacyItem("bike", "", ""), wheel, tire, fill, loose}, Fills: []string{"loose", "fill"}}
	r, tl := legacyReport(t, e)
	if len(r.Conflicts) != 0 {
		t.Fatalf("conflicts %+v", r.Conflicts)
	}
	direct := map[string][]DirectSpan{}
	for _, d := range tl.Direct {
		direct[d.PartID] = append(direct[d.PartID], d)
	}
	if f := direct["fill"]; len(f) != 1 || f[0].ParentID != "wheel" || f[0].Slot != "sealant" || !f[0].Start.Equal(legacyAt(3)) || !f[0].End.IsZero() {
		t.Fatalf("fill spans %+v", f)
	}
	if c := direct["tire"]; len(c) != 2 || c[0].GearID != "bike" || c[0].ParentID != "" || c[1].ParentID != "wheel" || !c[1].Start.Equal(legacyAt(10)) {
		t.Fatalf("tire spans %+v", c)
	}
	if l := direct["loose"]; len(l) != 2 || l[0].GearID != "bike" || l[0].ParentID != "" || !l[0].Start.Equal(legacyAt(4)) || l[1].Slot != "sealant_rear" {
		t.Fatalf("root fill spans %+v", l)
	}
	// Without the classification the fill reaches its parent at the takeover.
	e.Fills = nil
	_, tl = legacyReport(t, e)
	if !slices.ContainsFunc(tl.Direct, func(d DirectSpan) bool {
		return d.PartID == "fill" && d.ParentID == "wheel" && d.Start.Equal(legacyAt(10))
	}) {
		t.Fatalf("unclassified fill %+v", tl.Direct)
	}
}

// Legacy amounts are completed from the account's own evidence only: the
// one currency it ever used, the only gear a part was recorded at, stock
// for a part never at any gear. Everything else stays a review point per
// cause, and the source rows stay unchanged.
func TestLegacyCostDefaults(t *testing.T) {
	moved := legacyItem("moved", "b", "")
	items := []LegacyItem{legacyItem("a", "", ""), legacyItem("b", "", ""), legacyItem("onA", "a", ""), legacyItem("stock", "", ""), moved}
	items[3].Target.Kind = PartTarget
	costs := []LegacyCost{
		{Record: LegacyReference{"gear", "a"}, GearID: "a", Currency: "EUR", Hundredths: 100000, Date: "2025-01-01"},
		{Record: LegacyReference{"gear_components", "onA"}, PartID: "onA", Hundredths: 4000, Date: "2025-02-01"},
		{Record: LegacyReference{"gear_components", "stock"}, PartID: "stock", Hundredths: 3000},
		{Record: LegacyReference{"gear_components", "moved"}, PartID: "moved", Hundredths: 2000, Date: "2025-03-01"},
		{Record: LegacyReference{"gear_service_events", "s"}, PartID: "onA", ServiceID: "s", Hundredths: 850, Date: "2025-04-01"},
		{Record: LegacyReference{"gear_documents", "d"}, GearID: "a", Currency: "EUR", Hundredths: 850, Date: "2025-04-01"},
	}
	e := LegacyEvidence{Items: items, Costs: costs, Currencies: []string{"EUR"},
		Locations: []LegacyLocation{{ID: "l", PartID: "moved", GearID: "a", Start: legacyAt(1), End: legacyAt(2)}}}
	r, _ := legacyReport(t, e)
	byRecord := map[string]LegacyCostDefault{}
	for _, d := range r.CostDefaults {
		byRecord[d.Record.ID] = d
	}
	if d := byRecord["onA"]; d.Currency != "EUR" || d.CurrencyBasis != "account" || d.PayerGearID != "a" || d.PayerBasis != "gear" {
		t.Fatalf("part on one gear %+v", d)
	}
	if d := byRecord["stock"]; !d.Storage || d.PayerBasis != "stock" || d.PayerGearID != "" {
		t.Fatalf("stock part %+v", d)
	}
	if d := byRecord["moved"]; d.PayerBasis != "" || d.Currency != "EUR" {
		t.Fatalf("part on two gears %+v", d)
	}
	if d := byRecord["s"]; d.PayerGearID != "a" || d.Currency != "EUR" {
		t.Fatalf("service %+v", d)
	}
	if _, ok := byRecord["d"]; ok || r.Before.UnknownCurrency != 4 || r.After.UnknownCurrency != 0 || r.After.Amounts["EUR"] != 100000+4000+3000+2000+850+850 || r.Before.Amounts["EUR"] != 100850 {
		t.Fatalf("totals before %+v after %+v defaults %+v", r.Before, r.After, r.CostDefaults)
	}
	if hasLegacyConflict(r, "cost_currency") || !hasLegacyConflict(r, "cost_date") || !hasLegacyConflict(r, "cost_review") || e.Costs[1].Currency != "" {
		t.Fatalf("conflicts %+v", r.Conflicts)
	}
	resolved := ApplyLegacyCostDefaults(e.Costs, r.CostDefaults)
	if resolved[1].GearID != "a" || !resolved[2].Storage || resolved[3].GearID != "" || e.Costs[1].GearID != "" {
		t.Fatalf("applied %+v", resolved)
	}

	// Two currencies leave the currency open, one review point per amount.
	e.Currencies = []string{"CHF", "EUR"}
	r, _ = legacyReport(t, e)
	n := 0
	for _, c := range r.Conflicts {
		if c.Code == "cost_currency" {
			n++
		}
	}
	if n != 4 || r.After.UnknownCurrency != 4 {
		t.Fatalf("two currencies: %d review points, %+v", n, r.After)
	}
}

// The legacy swap order dates the rotation windows. A rotation that went
// round more than once hides the earlier windows and stays a review case;
// two active members are no rotation the swaps can date.
func TestLegacyRotationWindows(t *testing.T) {
	chain := func(id string) LegacyItem {
		c := legacyItem(id, "bike", "")
		c.InstalledAt = legacyAt(1)
		return c
	}
	member := func(id string, position int, active bool, swapped time.Time) LegacyMember {
		return LegacyMember{ID: "m" + id, GroupID: "g", PartID: id, Position: position, Active: new(active), LastSwappedAt: swapped}
	}
	evidence := func(members ...LegacyMember) LegacyEvidence {
		return LegacyEvidence{Items: []LegacyItem{legacyItem("bike", "", ""), chain("a"), chain("b"), chain("c")},
			Rotations: []LegacyRotation{{ID: "g", GearID: "bike"}}, Members: members}
	}
	spans := func(tl Timeline, id string) []Span {
		var out []Span
		for _, s := range tl.Effective {
			if s.PartID == id {
				out = append(out, s)
			}
		}
		return out
	}
	// a → b at day 4, b → c at day 6.
	r, tl := legacyReport(t, evidence(member("a", 1, false, legacyAt(4)), member("b", 2, false, legacyAt(6)), member("c", 3, true, time.Time{})))
	a, b, c := spans(tl, "a"), spans(tl, "b"), spans(tl, "c")
	if len(a) != 1 || !a[0].Start.Equal(legacyAt(1)) || !a[0].End.Equal(legacyAt(4)) ||
		len(b) != 1 || !b[0].Start.Equal(legacyAt(4)) || !b[0].End.Equal(legacyAt(6)) ||
		len(c) != 1 || !c[0].Start.Equal(legacyAt(6)) || !c[0].End.IsZero() || hasLegacyConflict(r, "rotation_history_incomplete") || hasLegacyConflict(r, "rotation_conflict") {
		t.Fatalf("complete rotation a %+v b %+v c %+v conflicts %+v", a, b, c, r.Conflicts)
	}
	// a → b at day 3, b → a at day 5, a → b at day 7: only the last windows are known.
	r, tl = legacyReport(t, evidence(member("a", 1, false, legacyAt(7)), member("b", 2, true, legacyAt(5))))
	a, b = spans(tl, "a"), spans(tl, "b")
	if len(a) != 1 || !a[0].Start.Equal(legacyAt(5)) || !a[0].End.Equal(legacyAt(7)) || len(b) != 1 || !b[0].Start.Equal(legacyAt(7)) ||
		!hasLegacyConflict(r, "rotation_history_incomplete") {
		t.Fatalf("wrapped rotation a %+v b %+v conflicts %+v", a, b, r.Conflicts)
	}
	// Two active members keep their legacy mounts and the review case.
	r, tl = legacyReport(t, evidence(member("a", 1, true, legacyAt(4)), member("b", 2, true, time.Time{})))
	if len(spans(tl, "a")) != 1 || !spans(tl, "a")[0].End.IsZero() || !hasLegacyConflict(r, "rotation_conflict") {
		t.Fatalf("contradictory rotation %+v conflicts %+v", tl.Effective, r.Conflicts)
	}
	// A chain recorded in two groups dates neither of them.
	e := evidence(member("a", 1, false, legacyAt(4)), member("b", 2, true, time.Time{}))
	e.Rotations = append(e.Rotations, LegacyRotation{ID: "h", GearID: "bike"})
	second := member("b", 1, false, legacyAt(3))
	second.ID, second.GroupID = "second", "h"
	e.Members = append(e.Members, second)
	if _, tl = legacyReport(t, e); len(spans(tl, "a")) != 1 || !spans(tl, "a")[0].End.IsZero() {
		t.Fatalf("shared member %+v", tl.Effective)
	}
}
