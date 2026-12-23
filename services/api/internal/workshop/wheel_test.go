package workshop

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func wheelFixture() (catalog.Registry, AssemblyChange) {
	r := gear.Schema.WorkshopCatalog()
	bike, wheel := r.Templates["bike"], r.Templates["bike.wheel"]
	start := AssemblyChange{ID: "start", At: time.Unix(1, 0), Moves: []Move{
		{PartID: "front", GearID: "bike", Slot: "wheel_front"},
		{PartID: "rear", GearID: "bike", Slot: "wheel_rear"},
		{PartID: "tube", ParentID: "rear", Slot: "tube"},
		{PartID: "fill", ParentID: "front", Slot: "sealant"},
	}, Definitions: []AssemblyDefinition{
		{Target: Target{GearTarget, "bike"}, TypeKey: "bike", Template: &bike},
		{Target: Target{GearTarget, "bottle"}, TypeKey: "bike.consumable.tire_sealant"},
		{Target: Target{PartTarget, "front"}, TypeKey: "bike.wheel", Template: &wheel},
		{Target: Target{PartTarget, "rear"}, TypeKey: "bike.wheel", Template: &wheel},
		{Target: Target{PartTarget, "tube"}, TypeKey: "bike.tube"},
		{Target: Target{PartTarget, "fill"}, TypeKey: "bike.tubeless_sealant"},
	}, Actions: []AssemblyAction{{Kind: InitialFill, PartID: "fill", ParentID: "front", Volume: 0.09, Unit: "l", ConfirmedClosed: true, PurchaseGearID: "bottle", FundingPostingID: "stock"}}}
	return r, start
}

func wheelStep(id string, order int64, moves ...Move) AssemblyChange {
	return AssemblyChange{ID: id, At: time.Unix(2, 0), Order: order, Moves: moves}
}

func requireAssemblyIssue(t *testing.T, r catalog.Registry, code, id string, ops ...AssemblyChange) {
	t.Helper()
	h, err := replayChanges(r, ops)
	if err != nil || !slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool { return i.Code == code && i.ChangeID == id && i.Blocking }) {
		t.Fatalf("expected %s on %s, got %+v err=%v", code, id, h.Issues, err)
	}
}

func TestFillOrderedRefillsRenewalAndDependentCorrections(t *testing.T) {
	r, start := wheelFixture()
	a, b := wheelStep("a", 1), wheelStep("b", 2)
	a.Actions = []AssemblyAction{{PartID: "fill", ParentID: "front", Kind: Refill, Volume: 35, Unit: "ml", TaskIDs: []string{"check"}, PostingIDs: []string{"labor"}}}
	b.Actions = []AssemblyAction{{PartID: "fill", ParentID: "front", Kind: Refill, Volume: 46, Unit: "ml"}}
	renew := wheelStep("renew", 3, Move{PartID: "fill"}, Move{PartID: "new", ParentID: "front", Slot: "sealant"})
	renew.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "new"}, TypeKey: "bike.tubeless_sealant"}}
	renew.Actions = []AssemblyAction{{Kind: RenewFill, PartID: "fill", ParentID: "front", ReplacementPartID: "new"}, {Kind: InitialFill, PartID: "new", ParentID: "front", Volume: 80, Unit: "ml", ConfirmedClosed: true}}
	h, err := replayChanges(r, []AssemblyChange{b, start, a, renew, b})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	s := h.Fills["fill"]
	if s.InitialML == nil || *s.InitialML != 90 || s.RefilledML != 81 || s.LastRefill == nil || s.LastRefill.VolumeML != 46 || h.Fills["new"].InitialML == nil || *h.Fills["new"].InitialML != 80 || h.Fills["new"].LastRefill != nil {
		t.Fatalf("fill = %+v", h.Fills)
	}
	if len(h.Events) != 5 || len(h.Events[2].TaskIDs) != 0 || !slices.Equal(h.Events[1].TaskIDs, []string{"check"}) || h.Events[0].FundingPostingID != "stock" || !slices.Equal(h.Events[1].PostingIDs, []string{"labor"}) {
		t.Fatalf("work = %+v", h.Events)
	}
	if got := h.Lifecycle.AtOrder(Target{PartTarget, "fill"}, b.At, 2); got.ParentID != "front" {
		t.Fatal(got)
	}
	if got := h.Lifecycle.AtOrder(Target{PartTarget, "fill"}, b.At, 3); got.State != StatusConsumed || got.Free {
		t.Fatal(got)
	}
	b.Order = 4
	requireAssemblyIssue(t, r, "inactiveFill", "b", start, a, b, renew)
	requireAssemblyIssue(t, r, "inactiveFill", "a", a, b)
}

func TestFillClosedAssemblyDecisionsAndRecordedRemoval(t *testing.T) {
	r, start := wheelFixture()
	start.Actions[0].ConfirmedClosed = false
	requireAssemblyIssue(t, r, "confirmClosed", "start", start)
	start.Definitions = append(start.Definitions, AssemblyDefinition{Target: Target{PartTarget, "a"}, TypeKey: "bike.tire"}, AssemblyDefinition{Target: Target{PartTarget, "b"}, TypeKey: "bike.tire"}, AssemblyDefinition{Target: Target{PartTarget, "tape"}, TypeKey: "bike.rim_tape"})
	start.Moves = append(start.Moves, Move{PartID: "a", ParentID: "front", Slot: "tire"}, Move{PartID: "tape", ParentID: "front", Slot: "rim_tape"})
	swap := wheelStep("swap", 1, Move{PartID: "a"}, Move{PartID: "b", ParentID: "front", Slot: "tire"})
	requireAssemblyIssue(t, r, "chooseFillDisposition", "swap", start, swap)
	swap.Actions = []AssemblyAction{{Kind: KeepFill, PartID: "fill", ParentID: "front"}}
	store := wheelStep("store", 2, Move{PartID: "front"})
	h, err := replayChanges(r, []AssemblyChange{start, swap, store})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	if got := h.Lifecycle.At(Target{PartTarget, "fill"}, store.At); got.ParentID != "front" || got.Free || got.GearID != "" {
		t.Fatal(got)
	}
	remove := wheelStep("remove", 3, Move{PartID: "tape"})
	remove.Actions = []AssemblyAction{{Kind: KeepFill, PartID: "fill", ParentID: "front", ConfirmedClosed: true}}
	requireAssemblyIssue(t, r, "openAssembly", "remove", start, swap, store, remove)
	remove.Actions[0].Kind = DiscardFill
	remove.Actions[0].ConfirmedClosed = false
	remove.Moves = append(remove.Moves, Move{PartID: "fill"})
	replace := wheelStep("replace", 4, Move{PartID: "new", ParentID: "front", Slot: "sealant"})
	replace.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "new"}, TypeKey: "bike.tubeless_sealant"}}
	replace.Actions = []AssemblyAction{{Kind: InitialFill, PartID: "new", ParentID: "front", ConfirmedClosed: true, Volume: 25, Unit: "ml"}}
	requireAssemblyIssue(t, r, "openAssembly", "replace", start, swap, store, remove, replace)
}

func TestFillSwitchAndCancel(t *testing.T) {
	r, start := wheelFixture()
	tube := wheelStep("tube", 1, Move{PartID: "other", ParentID: "front", Slot: "tube"})
	tube.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "other"}, TypeKey: "bike.tube"}}
	requireAssemblyIssue(t, r, "exclusiveAlternative", "tube", start, tube)
	tube.Moves = append(tube.Moves, Move{PartID: "fill"})
	tube.Actions = []AssemblyAction{{Kind: DiscardFill, PartID: "fill", ParentID: "front"}}
	h, err := replayChanges(r, []AssemblyChange{start, tube})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	if h.Lifecycle.At(Target{PartTarget, "tube"}, tube.At).ParentID != "rear" || h.Lifecycle.At(Target{PartTarget, "fill"}, tube.At).State != StatusConsumed {
		t.Fatal(h)
	}
	illegal := wheelStep("reuse", 2, Move{PartID: "other"}, Move{PartID: "fill", ParentID: "front", Slot: "sealant"})
	illegal.Actions = start.Actions
	if h, err := replayChanges(r, []AssemblyChange{start, tube, illegal}); err == nil && !h.Blocked() {
		t.Fatal("reused a consumed fill")
	}
	repair := wheelStep("repair", 2)
	repair.Actions = []AssemblyAction{{Kind: AssemblyRepair, PartID: "other", ParentID: "front"}}
	requireAssemblyIssue(t, r, "missingMount", "repair", start, repair)
	h, err = replayChanges(r, []AssemblyChange{start})
	if err != nil || h.Blocked() || h.Lifecycle.At(Target{PartTarget, "fill"}, tube.At).ParentID != "front" {
		t.Fatal("cancellation", h, err)
	}
}

func TestFillCannotMoveIndependentlyOrUseInvalidVolumeOrSource(t *testing.T) {
	r, start := wheelFixture()
	move := wheelStep("move", 1, Move{PartID: "tube"}, Move{PartID: "fill", ParentID: "rear", Slot: "sealant"})
	requireAssemblyIssue(t, r, "fillTransfer", "move", start, move)
	requireAssemblyIssue(t, r, "chooseFillDisposition", "store", start, wheelStep("store", 1, Move{PartID: "fill"}))
	free := wheelStep("free", 1)
	free.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "free"}, TypeKey: "bike.tubeless_sealant"}}
	requireAssemblyIssue(t, r, "unmountedFill", "free", free)
	for _, v := range []float64{0, -1, math.Inf(1), math.NaN(), math.MaxFloat64} {
		start.Actions[0].Volume = v
		requireAssemblyIssue(t, r, "invalidVolume", "start", start)
	}
	start.Actions[0].Volume = 0.1
	start.Actions[0].PurchaseGearID = "bike"
	requireAssemblyIssue(t, r, "incompatiblePurchase", "start", start)
}

func TestPartialReplacementValidatesHistoricalSizeAndLocation(t *testing.T) {
	r, start := wheelFixture()
	r.AddComponentType("custom.set", catalog.Type{ParentKey: "bike.spoke"})
	set := AssemblyDefinition{Target: Target{PartTarget, "set"}, TypeKey: "custom.set", Numbers: map[string]float64{"quantity": 32}}
	start.Definitions = append(start.Definitions, set)
	start.Moves = append(start.Moves, Move{PartID: "set", ParentID: "front", Slot: "spoke"})
	store := wheelStep("store", 1, Move{PartID: "front"})
	work := wheelStep("work", 3)
	work.Actions = []AssemblyAction{{Kind: PartialReplacement, PartID: "set", ParentID: "front", Count: 2, Side: "left", Position: "4"}}
	h, err := replayChanges(r, []AssemblyChange{start, work, store})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	if len(h.Events) != 2 || h.Events[1].SetSize == nil || *h.Events[1].SetSize != 32 || h.Events[1].Count != 2 || h.Events[1].Side != "left" {
		t.Fatal(h.Events)
	}
	for _, tc := range []struct {
		count int64
		code  string
	}{{0, "invalidCount"}, {33, "invalidCount"}, {32, "replaceSet"}} {
		work.Actions[0].Count = tc.count
		requireAssemblyIssue(t, r, tc.code, "work", start, work)
	}
	if err := json.Unmarshal([]byte(`{"count":1.5}`), &AssemblyAction{}); err == nil {
		t.Fatal("fractional repair")
	}
	work.Actions[0].Count = 2
	change := wheelStep("resize", 2)
	set.Numbers = map[string]float64{"quantity": 2}
	change.Definitions = []AssemblyDefinition{set}
	requireAssemblyIssue(t, r, "replaceSet", "work", start, work, change)
	change.Definitions[0].Numbers = nil
	requireAssemblyIssue(t, r, "confirmUnknownSize", "work", start, work, change)
	work.Actions[0].ConfirmedUnknownSize = true
	h, err = replayChanges(r, []AssemblyChange{start, work, change})
	if err != nil || h.Blocked() || h.Events[1].SetSize != nil {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	swap := wheelStep("swap", 2, Move{PartID: "set"}, Move{PartID: "next", ParentID: "front", Slot: "spoke"})
	set.Target.ID = "next"
	swap.Definitions = []AssemblyDefinition{set}
	requireAssemblyIssue(t, r, "missingMount", "work", start, store, work, swap)
}

func TestSetAndTapeReplacementPreservesHubAndFill(t *testing.T) {
	r, start := wheelFixture()
	for _, e := range []struct{ id, key, slot string }{{"set", "bike.spoke", "spoke"}, {"hub", "bike.hub", "hub"}, {"tape", "bike.rim_tape", "rim_tape"}} {
		start.Definitions = append(start.Definitions, AssemblyDefinition{Target: Target{PartTarget, e.id}, TypeKey: e.key, Numbers: map[string]float64{"quantity": 32}})
		start.Moves = append(start.Moves, Move{PartID: e.id, ParentID: "front", Slot: e.slot})
	}
	repair := wheelStep("repair", 1)
	repair.Actions = []AssemblyAction{{PartID: "set", ParentID: "front", Kind: PartialReplacement, Count: 2}}
	swap := wheelStep("swap", 2, Move{PartID: "set"}, Move{PartID: "tape"}, Move{PartID: "next", ParentID: "front", Slot: "spoke"}, Move{PartID: "band", ParentID: "front", Slot: "rim_tape"})
	swap.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "next"}, TypeKey: "bike.spoke"}, {Target: Target{PartTarget, "band"}, TypeKey: "bike.rim_tape"}}
	swap.Actions = []AssemblyAction{{Kind: KeepFill, PartID: "fill", ParentID: "front"}}
	h, err := replayChanges(r, []AssemblyChange{swap, repair, start})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	uses, err := ResolveUsage([]Assignment{{ActivityID: "ride", GearID: "bike", StartedAt: start.At, DistanceM: new(800000.)}}, h.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	distance := map[string]float64{}
	for _, u := range uses {
		distance[u.Target.ID] += u.Reading(DistanceM).Value
	}
	for _, id := range []string{"hub", "fill", "set", "tape"} {
		if distance[id] != 800000 {
			t.Fatalf("usage on %s: %v", id, distance)
		}
	}
	if distance["next"] != 0 || distance["band"] != 0 {
		t.Fatal(distance)
	}
	for _, span := range h.Timeline.Direct {
		if (span.PartID == "fill" || span.PartID == "hub") && (!span.Start.Equal(start.At) || !span.End.IsZero()) {
			t.Fatalf("split mount %+v", span)
		}
	}
}

func TestFreshInheritedFillFollowsStoredWheelAndRetainsHistoricalDefinition(t *testing.T) {
	r, start := wheelFixture()
	tube := wheelStep("tube", 1, Move{PartID: "fill"}, Move{PartID: "other", ParentID: "front", Slot: "tube"})
	tube.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "other"}, TypeKey: "bike.tube"}}
	tube.Actions = []AssemblyAction{{Kind: DiscardFill, PartID: "fill", ParentID: "front"}}
	restore := wheelStep("restore", 2, Move{PartID: "other"}, Move{PartID: "replacement", ParentID: "front", Slot: "sealant"})
	r.AddComponentType("personal.fluid", catalog.Type{ParentKey: "bike.tubeless_sealant"})
	p, ok := r.Part("personal.fluid")
	if !ok {
		t.Fatal("missing defaults")
	}
	restore.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "replacement"}, TypeKey: "personal.fluid", TypePath: []string{"bike.tubeless_sealant"}, Defaults: &p}}
	restore.Actions = []AssemblyAction{{Kind: InitialFill, PartID: "replacement", ParentID: "front", Volume: 70, Unit: "ml", ConfirmedClosed: true}}
	delete(r.ComponentTypes, "personal.fluid")
	store := wheelStep("store", 3, Move{PartID: "front"})
	transfer := wheelStep("transfer", 4, Move{PartID: "front", GearID: "next", Slot: "wheel_rear"})
	root := r.Templates["bike"]
	transfer.Definitions = []AssemblyDefinition{{Target: Target{GearTarget, "next"}, TypeKey: "bike", Template: &root}}
	h, err := replayChanges(r, []AssemblyChange{start, tube, restore, store, transfer})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	for _, tc := range []struct {
		id, gear, parent string
		order            int64
	}{
		{"tube", "bike", "rear", 4}, {"other", "", "", 4}, {"replacement", "", "front", 3}, {"replacement", "next", "front", 4},
	} {
		a := h.Lifecycle.AtOrder(Target{PartTarget, tc.id}, transfer.At, tc.order)
		if a.GearID != tc.gear || a.ParentID != tc.parent {
			t.Errorf("%+v availability %+v", tc, a)
		}
	}
}

func TestWorkRejectsAmbiguousAndContradictoryEvidence(t *testing.T) {
	r, start := wheelFixture()
	for _, a := range []AssemblyAction{
		{Kind: "unknown", PartID: "fill", ParentID: "front"},
		{Kind: RenewFill, PartID: "fill", ParentID: "front"},
		{Kind: KeepFill, PartID: "fill", ParentID: "front", Volume: 1, Unit: "ml"},
		{Kind: Refill, PartID: "fill", ParentID: "front", Volume: 1, Unit: "ml", TaskIDs: []string{"a", "a"}},
		{Kind: Refill, PartID: "fill", ParentID: "front", Volume: 1, Unit: "ml", PostingIDs: []string{"stock"}, FundingPostingID: "stock"},
	} {
		work := wheelStep("invalid", 1)
		work.Actions = []AssemblyAction{a}
		if _, err := replayChanges(r, []AssemblyChange{start, work}); err == nil {
			t.Errorf("accepted %+v", a)
		}
	}
	dup := start
	dup.Actions = slices.Clone(start.Actions)
	dup.Actions[0].Volume = 0.15
	if _, err := replayChanges(r, []AssemblyChange{start, dup}); err == nil {
		t.Fatal("conflicting duplicate")
	}
}

func TestClosureConfirmationCoversOnlyThenRequiredSlots(t *testing.T) {
	r, start := wheelFixture()
	wheel := r.Templates["bike.wheel"]
	wheel.Slots = slices.Clone(wheel.Slots)
	for i, s := range wheel.Slots {
		if s.Key == "sealant" {
			wheel.Slots[i].RequiresClosed = slices.Concat(s.RequiresClosed, []string{"rim"})
		}
	}
	change := wheelStep("requirements", 1)
	change.Definitions = []AssemblyDefinition{{Target: Target{PartTarget, "front"}, TypeKey: "bike.wheel", Template: &wheel}}
	requireAssemblyIssue(t, r, "confirmClosed", "requirements", start, change)
	change.Actions = []AssemblyAction{{Kind: KeepFill, PartID: "fill", ParentID: "front", ConfirmedClosed: true}}
	if h, err := replayChanges(r, []AssemblyChange{start, change}); err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
}

func TestFillAtAnEarlierInstant(t *testing.T) {
	r, start := wheelFixture()
	refill := func(id string, at int64, ml float64) AssemblyChange {
		return AssemblyChange{ID: id, At: time.Unix(at, 0), Actions: []AssemblyAction{{Kind: Refill, PartID: "fill", ParentID: "front", Volume: ml, Unit: "ml"}}}
	}
	h, err := replayChanges(r, []AssemblyChange{start, refill("a", 10, 35), refill("b", 20, 46)})
	if err != nil || h.Blocked() {
		t.Fatalf("%v %+v", err, h.Issues)
	}
	if fill, ok := h.FillAt("fill", time.Unix(0, 0)); ok {
		t.Fatalf("before it was filled: %+v", fill)
	}
	for _, want := range []struct {
		at       int64
		refilled float64
		count    int
		last     string
	}{{1, 0, 0, ""}, {10, 35, 1, "a"}, {19, 35, 1, "a"}, {20, 81, 2, "b"}} {
		fill, ok := h.FillAt("fill", time.Unix(want.at, 0))
		last := ""
		if fill.LastRefill != nil {
			last = fill.LastRefill.ChangeID
		}
		if !ok || *fill.InitialML != 90 || fill.RefilledML != want.refilled || fill.RefillCount != want.count || last != want.last {
			t.Fatalf("at %d: %+v", want.at, fill)
		}
	}
}

// Legacy records carry no initial fill. The fill continues with an unknown
// initial volume and accepts refills, while a new fill still needs one.
func TestLegacyFillContinuesWithoutInitialFill(t *testing.T) {
	r := gear.Schema.WorkshopCatalog()
	initial := map[Target]AssemblyDefinition{}
	for _, d := range []AssemblyDefinition{
		{Target: Target{GearTarget, "bike"}, TypeKey: "bike"},
		{Target: Target{PartTarget, "wheel"}, TypeKey: "bike.wheel"},
		{Target: Target{PartTarget, "fill"}, TypeKey: "bike.tubeless_sealant"},
	} {
		initial[d.Target] = d.resolve(r)
	}
	baseline := AssemblyChange{Legacy: true, ID: "baseline", At: time.Unix(1, 0), Moves: []Move{
		{PartID: "wheel", GearID: "bike", Slot: "wheel_front"},
		{PartID: "fill", ParentID: "wheel", Slot: "sealant"},
	}}
	refill := AssemblyChange{ID: "refill", At: time.Unix(2, 0), Actions: []AssemblyAction{{Kind: Refill, PartID: "fill", ParentID: "wheel", Volume: 30, Unit: "ml"}}}
	h, err := replayAssemblies(r, r, []AssemblyChange{baseline, refill}, maps.Clone(initial), nil, nil)
	if err != nil || len(h.Issues) != 0 {
		t.Fatalf("legacy fill %+v, %v", h.Issues, err)
	}
	if s, ok := h.Fills["fill"]; !ok || s.InitialML != nil || s.RefilledML != 30 || s.LastRefill == nil {
		t.Fatalf("fill = %+v", h.Fills)
	}
	baseline.Legacy = false
	h, err = replayAssemblies(r, r, []AssemblyChange{baseline}, maps.Clone(initial), nil, nil)
	if err != nil || !slices.ContainsFunc(h.Issues, func(i AssemblyIssue) bool { return i.Code == "initialFillRequired" && i.Blocking }) {
		t.Fatalf("new fill %+v, %v", h.Issues, err)
	}
}
