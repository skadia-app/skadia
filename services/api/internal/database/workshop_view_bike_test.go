package database

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopBikePositionClarifiesNamedMount(t *testing.T) {
	first, mounted, clarified := workshopViewDay(1, 1), workshopViewDay(2, 1), workshopViewDay(3, 1)
	changes := []workshop.Change{
		{At: first, Moves: []workshop.Move{{PartID: "p", GearID: "b"}}},
		{At: mounted, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "custom"}}},
		{At: clarified, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "custom", BikePosition: workshop.BikeLeft, PositionReason: "precision"}}},
	}
	rides := []workshop.Assignment{
		workshopViewUse("b", "former", first, 1400000, 100),
		workshopViewUse("a", "before", clarified.Add(-time.Nanosecond), 1800000, 200),
		workshopViewUse("a", "boundary", clarified, 100000, 30),
	}
	rides[1].MovingTimeS, rides[2].MovingTimeS = new(int64(800)), new(int64(40))
	s := workshopViewFixture(t, changes, rides)
	s.catalog = gear.NewAccountCatalog(gear.Schema)
	s.projection.Definitions = map[workshop.Target]workshop.AssemblyDefinition{
		workshopGear("a"): {Target: workshopGear("a"), TypeKey: "bike", Scope: "bike"},
		workshopPart("p"): {Target: workshopPart("p"), TypeKey: "bike.trigger"},
	}
	q := WorkshopQuery{Part: "p", Gear: "a", Section: "intervals", AsOf: "2025-02-28", Mount: "asOf"}
	v := workshopViewRead(t, s, q)
	if len(v.Gear.BikeSlots) != 6 || !v.Part.At.NeedsPosition || v.Part.At.Position != "custom" || v.Part.Group.Position != "custom" {
		t.Fatalf("historic place: %+v, %+v", v.Part.At, v.Part.Group)
	}
	today := v.Part.Today
	if today.Slot != "custom" || today.Position != workshop.BikeLeft || today.BikePosition != workshop.BikeLeft ||
		today.PositionReason != "precision" || today.NeedsPosition || !today.Since.Equal(mounted) || !today.DirectSince.Equal(mounted) {
		t.Fatalf("today: %+v", today)
	}
	if v.Part.Lifetime[workshop.DistanceM].Value != 3300000 || v.Part.SinceMount[workshop.DistanceM].Value != 1900000 ||
		v.Part.SinceDirect[workshop.DistanceM].Value != 1900000 || v.Part.SinceMount[workshop.MovingTimeS].Value != 840 ||
		len(v.Intervals) != 1 || !v.Intervals[0].PositionFrom.Equal(clarified) || v.Intervals[0].PreviousPosition != "custom" ||
		v.Intervals[0].Totals[workshop.Uses].Value != 2 {
		t.Fatalf("continuous mounting: %+v, %+v", v.Part.SinceMount, v.Intervals)
	}
	q.Position = workshop.BikeLeft
	if v = workshopViewRead(t, s, q); len(v.Intervals) != 0 || v.Part.Group != nil {
		t.Fatalf("future position included: %+v", v.Intervals)
	}
	q.AsOf, q.Mount = "", "period"
	v = workshopViewRead(t, s, q)
	if len(v.Intervals) != 1 || !v.Intervals[0].Start.Equal(clarified) || !v.Part.Group.Start.Equal(clarified) ||
		v.Part.Totals[workshop.DistanceM].Value != 100000 || v.Part.Totals[workshop.ElevationGainM].Value != 30 || v.Part.Totals[workshop.MovingTimeS].Value != 40 {
		t.Fatalf("position totals: %+v, %+v", v.Part.Totals, v.Intervals)
	}
	if d := v.Intervals[0].Recorded; d == nil || !d.Start.Equal(mounted) || !d.End.IsZero() || d.Slot != "custom" || d.BikePosition != workshop.BikeLeft {
		t.Fatalf("correction should address the whole attachment: %+v", d)
	}
	q.Section, q.Interval = "evidence", clarified.Format(time.RFC3339Nano)
	if v = workshopViewRead(t, s, q); len(v.Evidence) != 1 || v.Evidence[0].ActivityID != "boundary" || v.IntervalTotals[workshop.Uses].Value != 1 {
		t.Fatalf("boundary evidence: %+v", v.Evidence)
	}
	v = workshopViewRead(t, s, WorkshopQuery{Part: "p", View: "compare", Position: workshop.BikeLeft,
		From: "2025-03-01", Through: "2025-03-01", SecondFrom: "2025-02-01", SecondThrough: "2025-02-28"})
	if v.Part.Totals[workshop.DistanceM].Value != 100000 || v.Part.SecondTotals[workshop.DistanceM].Value != 0 ||
		len(v.Costs.Periods) != 2 || v.Costs.Periods[1].Usage[workshop.DistanceM].Value != 0 {
		t.Fatalf("position comparison: %+v, %+v", v.Part.Totals, v.Part.SecondTotals)
	}
	v = workshopViewRead(t, s, WorkshopQuery{Section: "operations"})
	if len(v.Exchanges["2"]) != 0 {
		t.Fatalf("clarification treated as a replacement: %+v", v.Exchanges)
	}
	history, err := s.componentHistory("p", nil)
	if err != nil || len(history) != 2 || history[0].DistanceM != 1900000 || !recordedAt(history[0].InstalledAt).Equal(mounted) {
		t.Fatalf("component history: %+v, %v", history, err)
	}
	before := workshopViewFixture(t, changes[:2], rides)
	old, err := before.usage(before.projection)
	if err != nil {
		t.Fatal(err)
	}
	var preview WorkshopPreview
	if _, err := before.evaluateImpact(&preview, s.projection, old); err != nil {
		t.Fatal(err)
	}
	after := preview.MountImpact.After.Effective
	if len(preview.Impact) != 1 || !slices.Equal(preview.Impact[0].Activities, []string{"boundary"}) ||
		len(after) != 1 || !after[0].Start.Equal(mounted) || !after[0].PositionFrom.Equal(clarified) ||
		after[0].DistanceM != 1900000 || after[0].Totals[workshop.ElevationGainM].Value != 230 {
		t.Fatalf("preview: %+v, %+v", preview.Impact, after)
	}
}

func TestWorkshopBikePositionTakeoverAndExplicitRestart(t *testing.T) {
	start, restart := workshopViewDay(1, 1), workshopViewDay(2, 1)
	baseline := workshop.Change{ID: "original", At: start, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "custom"}}}
	changes := []workshop.Change{baseline,
		{At: start, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "custom", BikePosition: workshop.BikeLeft, PositionReason: "precision"}}},
	}
	rides := []workshop.Assignment{workshopViewUse("a", "initial", start, 1500, 0), workshopViewUse("a", "new", restart, 2000, 0)}
	read := func() WorkshopView {
		t.Helper()
		s := workshopViewFixture(t, changes, rides)
		s.projection.Legacy = &workshop.Takeover{At: start, Baseline: []workshop.Change{baseline}}
		return workshopViewRead(t, s, WorkshopQuery{Part: "p", Section: "intervals"})
	}
	v := read()
	for _, totals := range []WorkshopTotals{v.Part.SinceMount, v.Part.SinceDirect} {
		if c := totals[workshop.DistanceM]; c.Certainty != workshop.CertaintyMinimum || c.Minimum != 3500 || !c.HistoryGap {
			t.Fatalf("clarification lost the unknown start: %+v", c)
		}
	}
	changes = append(changes,
		workshop.Change{At: restart, Moves: []workshop.Move{{PartID: "p", PositionReason: "storage"}}},
		workshop.Change{At: restart, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "custom", BikePosition: workshop.BikeLeft, PositionReason: "mount"}}})
	v = read()
	if len(v.Intervals) != 2 || !v.Part.Today.Since.Equal(restart) || !v.Part.Today.DirectSince.Equal(restart) ||
		v.Part.SinceMount[workshop.DistanceM].Value != 2000 || v.Part.SinceDirect[workshop.DistanceM].Value != 2000 ||
		v.Part.Lifetime[workshop.DistanceM].Value != 3500 || v.Part.SinceDirect[workshop.Uses].Value != 1 ||
		v.Intervals[0].Totals[workshop.DistanceM].Value != 1500 || v.Intervals[1].Totals[workshop.DistanceM].Value != 2000 {
		t.Fatalf("ordered removal and return: %+v, %+v", v.Part.Today, v.Intervals)
	}
}

func TestWorkshopBikePositionStoredAssemblyAndTransfers(t *testing.T) {
	start, on, moved, stored, back := workshopViewDay(1, 1), workshopViewDay(2, 1), workshopViewDay(3, 1), workshopViewDay(4, 1), workshopViewDay(5, 1)
	s := workshopViewFixture(t, []workshop.Change{
		{At: start, Moves: []workshop.Move{{PartID: "p", ParentID: "wheel", Slot: "neutral", BikePosition: workshop.BikeRight, PositionReason: "mount"}}},
		{At: on, Moves: []workshop.Move{{PartID: "wheel", GearID: "a", Slot: "bar"}}},
		{At: moved, Moves: []workshop.Move{{PartID: "wheel"}, {PartID: "r", GearID: "a", Slot: "bar"},
			{PartID: "p", ParentID: "r", Slot: "other", BikePosition: workshop.BikeRight, PositionReason: "transfer"}}},
		{At: stored, Moves: []workshop.Move{{PartID: "r"}}},
		{At: back, Moves: []workshop.Move{{PartID: "r", GearID: "b", Slot: "bar"}}},
	}, []workshop.Assignment{
		workshopViewUse("a", "not-yet", start, 999, 0), workshopViewUse("a", "first", on, 100, 10),
		workshopViewUse("a", "next", moved, 200, 20), workshopViewUse("a", "stored", stored, 999, 0),
		workshopViewUse("b", "other", back, 300, 30),
	})
	v := workshopViewRead(t, s, WorkshopQuery{Part: "p", AsOf: "2025-04-02", Section: "intervals"})
	if v.Part.At.ParentID != "r" || v.Part.At.GearID != "" || v.Part.At.BikePosition != workshop.BikeRight ||
		!v.Part.At.Since.IsZero() || !v.Part.At.DirectSince.Equal(moved) || len(v.Intervals) != 2 || !v.Intervals[0].Start.Equal(on) ||
		!v.Part.Today.Since.Equal(back) || !v.Part.Today.DirectSince.Equal(moved) || v.Part.SinceDirect[workshop.DistanceM].Value != 500 ||
		v.Part.SinceMount[workshop.DistanceM].Value != 300 || v.Part.Lifetime[workshop.DistanceM].Value != 600 {
		t.Fatalf("stored and remounted: %+v, %+v, %+v", v.Part.At, v.Part.Today, v.Intervals)
	}
	v = workshopViewRead(t, s, WorkshopQuery{Section: "operations"})
	if !slices.ContainsFunc(v.Exchanges["3"], func(e WorkshopExchange) bool {
		return e.RemovedPartID == "p" && e.Position == workshop.BikeRight && e.RemovedSince.Equal(on) && e.RemovedTotals[workshop.DistanceM].Value == 300
	}) {
		t.Fatalf("removal with the carrier: %+v", v.Exchanges)
	}
}

func TestWorkshopBikePositionPairAndSideChange(t *testing.T) {
	start, split, move := workshopViewDay(1, 1), workshopViewDay(2, 1), workshopViewDay(3, 1)
	changes := []workshop.Change{
		{At: start, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "neutral"}}},
		{At: split, Moves: []workshop.Move{{PartID: "p", GearID: "a", Slot: "neutral", BikePosition: workshop.BikeLeft, PositionReason: "pair"},
			{PartID: "r", GearID: "a", Slot: "extra", BikePosition: workshop.BikeRight, PositionReason: "mount"}}},
	}
	rides := []workshop.Assignment{workshopViewUse("a", "early", start, 100, 0), workshopViewUse("a", "pair", split, 200, 0)}
	s := workshopViewFixture(t, changes, rides)
	v := workshopViewRead(t, s, WorkshopQuery{Section: "operations", Part: "p"})
	ex := v.Exchanges["1"]
	if len(ex) != 1 || ex[0].RemovedPartID != "p" || ex[0].MountedPartID != "r" || ex[0].Position != workshop.BikeRight ||
		!v.Part.Today.DirectSince.Equal(start) || v.Part.SinceMount[workshop.DistanceM].Value != 300 {
		t.Fatalf("pair: %+v, %+v", ex, v.Part.Today)
	}
	changes = append(changes, workshop.Change{At: move, Moves: []workshop.Move{
		{PartID: "p", GearID: "a", Slot: "neutral", BikePosition: workshop.BikeRight, PositionReason: "mount"},
		{PartID: "r", GearID: "a", Slot: "extra", BikePosition: workshop.BikeLeft, PositionReason: "mount"},
	}})
	s = workshopViewFixture(t, changes, append(rides, workshopViewUse("a", "swapped", move, 300, 0)))
	v = workshopViewRead(t, s, WorkshopQuery{Section: "operations", Part: "p"})
	if !v.Part.Today.DirectSince.Equal(move) || !v.Part.Today.Since.Equal(move) || v.Part.SinceMount[workshop.Uses].Value != 1 ||
		len(v.Exchanges["2"]) != 2 || v.Exchanges["2"][0].MountedPartID != "r" || v.Exchanges["2"][0].Position != workshop.BikeLeft {
		t.Fatalf("side changed across local slots: %+v, %+v", v.Part.Today, v.Exchanges)
	}
}

func TestWorkshopBikePositionExchangeOfLoadedCarriers(t *testing.T) {
	start, swap := workshopViewDay(1, 1), workshopViewDay(3, 1)
	initial := workshop.Change{At: start, Moves: []workshop.Move{
		{PartID: "bar1", GearID: "a", Slot: "bar"}, {PartID: "bar2", GearID: "b", Slot: "bar"},
		{PartID: "p", ParentID: "bar1", Slot: "custom", BikePosition: workshop.BikeRight, PositionReason: "mount"},
		{PartID: "r", ParentID: "bar2", Slot: "other", BikePosition: workshop.BikeRight, PositionReason: "mount"},
	}}
	install := workshop.Change{At: swap, Moves: []workshop.Move{{PartID: "bar1", GearID: "b", Slot: "bar"}, {PartID: "bar2", GearID: "a", Slot: "bar"}}}
	remove := workshop.Change{At: swap, Moves: []workshop.Move{{PartID: "bar1"}, {PartID: "bar2"}}}
	rides := []workshop.Assignment{
		workshopViewUse("a", "before", start, 100, 0), workshopViewUse("a", "after-a", swap, 200, 0), workshopViewUse("b", "after-b", swap, 300, 0),
	}
	for _, steps := range [][]workshop.Change{{initial, install}, {initial, remove, install}} {
		s := workshopViewFixture(t, steps, rides)
		v := workshopViewRead(t, s, WorkshopQuery{Part: "p", Section: "operations"})
		if v.Part.Today.GearID != "b" || !v.Part.Today.Since.Equal(swap) || !v.Part.Today.DirectSince.Equal(start) ||
			v.Part.SinceDirect[workshop.DistanceM].Value != 400 || v.Part.SinceMount[workshop.DistanceM].Value != 300 {
			t.Fatalf("carrier swap: %+v", v.Part.Today)
		}
		for _, query := range []WorkshopQuery{
			{Section: "operations", From: "2025-03-01", Through: "2025-03-31"},
			{Section: "operations", From: "2025-03-01", Through: "2025-03-31", Limit: 1, Order: "desc"},
		} {
			page := workshopViewRead(t, s, query)
			got := map[string]string{}
			for _, list := range page.Exchanges {
				for _, e := range list {
					if e.Position != workshop.BikeRight {
						continue
					}
					got[e.GearID] += e.RemovedPartID + "-" + e.MountedPartID
					if e.GearID == "a" && (!e.RemovedSince.Equal(start) || e.RemovedTotals[workshop.DistanceM].Value != 100) {
						t.Fatalf("outgoing usage: %+v", e)
					}
				}
			}
			if got["a"] != "p-r" || got["b"] != "r-p" {
				t.Fatalf("exchanges: %+v", page.Exchanges)
			}
		}
	}
}

func TestWorkshopBikePositionExchangeBatch(t *testing.T) {
	start, swap := workshopViewDay(1, 1), workshopViewDay(3, 1)
	mount := func(part string) workshop.Move {
		return workshop.Move{PartID: part, GearID: "a", BikePosition: workshop.BikeRight, PositionReason: "mount"}
	}
	other := mount("wheel")
	other.BikePosition = workshop.BikeLeft
	s := workshopViewFixture(t, []workshop.Change{
		{At: start, Moves: []workshop.Move{mount("p")}},
		{At: swap, Moves: []workshop.Move{{PartID: "p"}}},
		{At: swap, Moves: []workshop.Move{mount("wheel")}},
		{At: swap, Moves: []workshop.Move{{PartID: "wheel"}}},
		{At: swap, Moves: []workshop.Move{other}},
		{At: swap, Moves: []workshop.Move{{PartID: "wheel"}}},
		{At: swap, Moves: []workshop.Move{mount("r")}},
	}, nil)
	q := WorkshopQuery{Section: "operations", From: "2025-03-01", Through: "2025-03-31"}
	view := workshopViewRead(t, s, q)
	if got := view.Exchanges["1"]; len(got) != 1 || got[0].RemovedPartID != "p" || got[0].MountedPartID != "r" ||
		!slices.Equal(got[0].IntermediateOperationIDs, []string{"2", "3"}) {
		t.Fatalf("intermediate occupant: %+v", view.Exchanges)
	}
	for _, id := range []string{"2", "3", "4", "5", "6"} {
		if len(view.Exchanges[id]) != 0 {
			t.Fatalf("counted twice: %+v", view.Exchanges)
		}
	}
	last := q
	last.Limit, last.Order = 1, "desc"
	if got := workshopViewRead(t, s, last).Exchanges["6"]; len(got) != 1 ||
		!slices.Equal(got[0].IntermediateOperationIDs, []string{"2", "3"}) {
		t.Fatalf("arrival page lost intermediate moves: %+v", got)
	}
	s.history[6].RequestID = "unrelated"
	var err error
	if s.projection, err = workshop.Replay(s.history); err != nil {
		t.Fatal(err)
	}
	view = workshopViewRead(t, s, q)
	if len(view.Exchanges["1"]) != 1 || view.Exchanges["1"][0].MountedPartID != "" ||
		len(view.Exchanges["6"]) != 1 || view.Exchanges["6"][0].RemovedPartID != "" ||
		len(view.Exchanges["1"][0].IntermediateOperationIDs) != 0 || len(view.Exchanges["6"][0].IntermediateOperationIDs) != 0 {
		t.Fatalf("combined separate requests: %+v", view.Exchanges)
	}
}

func TestWorkshopBikeRemoteExchangeOnlyPairsUnambiguousReplacements(t *testing.T) {
	for _, gear := range []string{"bike", ""} {
		change := func(parent, removed, mounted string) bikeExchange {
			entry := WorkshopExchange{
				GearID: gear, ParentID: parent, Slot: workshop.BikeRemoteLeft, Position: workshop.BikeRemoteLeft,
				RemovedPartID: removed, MountedPartID: mounted,
			}
			return bikeExchange{entry, "swap"}
		}
		for _, transfer := range []bool{true, false} {
			b := bikeExchanges{
				left: []bikeExchange{change("original", "first", ""), change("original", "second", "")},
				came: []bikeExchange{change("original", "", "replacement")},
			}
			if transfer {
				b.came = append(b.came, change("next", "", "second"))
			}
			changes := map[string][]WorkshopExchange{}
			b.appendTo(changes, map[string]bool{"swap": true})
			exchanges := changes["swap"]
			var pairs int
			for _, e := range exchanges {
				if e.RemovedPartID != "" && e.MountedPartID != "" {
					if !transfer || e.RemovedPartID != "first" || e.MountedPartID != "replacement" {
						t.Fatalf("unexpected replacement: %+v", e)
					}
					pairs++
				}
			}
			if len(exchanges) != 3 || transfer && pairs != 1 {
				t.Fatalf("gear %q, transfer %t: %+v", gear, transfer, exchanges)
			}
		}
	}
}
