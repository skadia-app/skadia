package workshop

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func leverHistory(t *testing.T, m Mounting) *journal {
	t.Helper()
	j := &journal{}
	data, err := json.Marshal(Effects{Moves: []Move{{PartID: m.PartID, GearID: m.GearID, ParentID: m.ParentID, Slot: m.Slot}}})
	if err != nil {
		t.Fatal(err)
	}
	j.add("move", m.PartID, m.Start, "", string(data))
	if !m.Until.IsZero() {
		j.add("move", m.PartID, m.Until, "", moves(`{"partId":"lever","positionReason":"storage"}`))
	}
	return j
}

func leverPrecision() Mounting {
	return Mounting{PartID: "lever", GearID: "bike", Slot: "shift_lever", Start: day(2), From: day(10), Until: day(20),
		BikePosition: BikeLeft, PositionReason: "precision"}
}

func TestMountingPrecisionKeepsRecordedAttachment(t *testing.T) {
	for _, tc := range []struct {
		name, slot            string
		parent, open, atStart bool
	}{
		{"open without slot", "", false, true, false},
		{"closed old slot", "shift_lever", false, false, false},
		{"custom slot on an assembly", "custom", true, false, false},
		{"at installation on assembly", "", true, true, true},
		{"at installation on gear", "shift_lever", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := leverPrecision()
			m.Slot = tc.slot
			if tc.parent {
				m.GearID, m.ParentID = "", "bar"
			}
			if tc.open {
				m.Until = time.Time{}
			}
			if tc.atStart {
				m.From = m.Start
			}
			j := leverHistory(t, m)
			before, err := Replay(j.ops)
			if err != nil {
				t.Fatal(err)
			}
			p, changes, findings := j.apply(t, m)
			if len(findings) != 0 || len(changes) != 1 || changes[0].Supersedes != "" || !changes[0].At.Equal(m.From) {
				t.Fatalf("changes %+v, findings %+v", changes, findings)
			}
			d := p.Timeline.Direct
			if len(d) != 2 || d[0].Start != m.Start || d[0].End != m.From || d[0].BikePosition != "" ||
				d[1].Start != m.From || d[1].End != m.Until || d[1].Slot != m.Slot || d[1].ParentID != m.ParentID ||
				d[1].GearID != m.GearID || d[1].BikePosition != BikeLeft || d[1].PositionReason != "precision" ||
				!d[1].ContinuesMount() || d[1].MountedSince() != m.Start {
				t.Fatalf("direct %+v", d)
			}
			if effects, err := MountingEffects(before, p, j.ops[len(j.ops)-1:]); err != nil || len(effects) != 0 {
				t.Fatalf("clarification reported as a new or ineffective mounting: %+v, %v", effects, err)
			}
			j.add("cancel", "lever", day(28), j.ops[len(j.ops)-1].ID, "{}")
			back, err := Replay(j.ops)
			if err != nil || !slices.Equal(back.Timeline.Direct, before.Timeline.Direct) {
				t.Fatalf("cancellation: %+v, %v", back.Timeline.Direct, err)
			}
		})
	}
}

func TestMountingPrecisionRequiresUnchangedPeriodAndLocalPlace(t *testing.T) {
	j := leverHistory(t, leverPrecision())
	p, err := Replay(j.ops)
	if err != nil {
		t.Fatal(err)
	}
	for name, alter := range map[string]func(*Mounting){
		"no installation":          func(m *Mounting) { m.Start = time.Time{} },
		"before":                   func(m *Mounting) { m.From = day(1) },
		"at end":                   func(m *Mounting) { m.From = m.Until },
		"later end":                func(m *Mounting) { m.Until = day(25) },
		"missing end":              func(m *Mounting) { m.Until = time.Time{} },
		"new parent":               func(m *Mounting) { m.GearID, m.ParentID = "", "bar" },
		"new slot":                 func(m *Mounting) { m.Slot = BikeLeft },
		"no side":                  func(m *Mounting) { m.BikePosition = "" },
		"other family":             func(m *Mounting) { m.BikePosition = BikeCrank },
		"pair without replacement": func(m *Mounting) { m.PositionReason = "pair" },
	} {
		m := leverPrecision()
		alter(&m)
		changes, findings, err := p.PlanMountings(j.ops, []Mounting{m}, day(30))
		if len(changes) != 0 || err == nil && len(findings) == 0 {
			t.Errorf("%s accepted: %+v, %+v", name, changes, findings)
		}
	}
}

func TestMountingDatesKeepSideBoundaryAndRemoval(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		slot                   string
		precision, from, until int
		blocked                bool
	}{
		{"later installation", "", 10, 5, 20, false},
		{"shorter period", "shift_lever", 10, 4, 17, false},
		{"installation now meets precision", "custom", 10, 10, 22, false},
		{"precision originally at installation", "custom", 2, 1, 21, false},
		{"installation behind precision", "", 10, 11, 20, true},
		{"end on precision", "custom", 10, 2, 10, true},
		{"end before precision", "shift_lever", 10, 2, 8, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := leverPrecision()
			m.From, m.Slot = day(tc.precision), tc.slot
			j := leverHistory(t, m)
			_, _, _ = j.apply(t, m)
			id := j.ops[len(j.ops)-1].ID
			m.From, m.Until = day(tc.from), day(tc.until)
			m.BikePosition, m.PositionReason = "", ""
			p, changes, findings := j.apply(t, m)
			if tc.blocked {
				if len(changes) != 0 || len(findings) != 1 || findings[0].Confirmable() || findings[0].OperationID != id {
					t.Fatalf("expected blocking finding for %s: %+v, %+v", id, changes, findings)
				}
				return
			}
			if len(findings) > 0 || len(changes) == 0 || !slices.ContainsFunc(p.Operations, func(op Operation) bool { return op.ID == id }) {
				t.Fatalf("changes %+v, findings %+v", changes, findings)
			}
			if tc.from == tc.precision && !slices.ContainsFunc(changes, func(c PlannedChange) bool {
				return c.BeforeID == id && c.Supersedes == j.ops[0].ID && c.Kind == "move"
			}) {
				t.Fatalf("lost original installation when ordering correction: %+v", changes)
			}
			d := p.Timeline.Direct
			if len(d) != 2 || d[0].Start != m.From || d[0].End != day(tc.precision) || d[0].BikePosition != "" ||
				d[1].Start != d[0].End || d[1].BikePosition != BikeLeft || d[1].End != m.Until || !d[1].ContinuesMount() {
				t.Fatalf("direct %+v", d)
			}
			if last := p.Operations[len(p.Operations)-1]; p.journal.effects[last.ID].Moves[0].PositionReason != "storage" {
				t.Fatalf("lost storage removal: %+v", last)
			}
		})
	}
}

func TestMountingPositionSurvivesCorrection(t *testing.T) {
	m := leverPrecision()
	m.PositionReason, m.Start, m.Slot = "transfer", time.Time{}, "custom"
	m.GearID, m.ParentID = "", "bar"
	j := &journal{}
	_, changes, findings := j.apply(t, m)
	if len(changes) != 2 || len(findings) != 0 {
		t.Fatalf("initial changes %+v, findings %+v", changes, findings)
	}
	m.Start, m.From = m.From, day(5)
	m.PositionReason, m.BikePosition = "", ""
	p, changes, findings := j.apply(t, m)
	if len(changes) != 1 || len(findings) != 0 || len(p.Timeline.Direct) != 1 {
		t.Fatalf("correction %+v, findings %+v, direct %+v", changes, findings, p.Timeline.Direct)
	}
	if d := p.Timeline.Direct[0]; d.Start != day(5) || d.BikePosition != BikeLeft || d.PositionReason != "transfer" || d.Slot != "custom" {
		t.Fatalf("lost position on correction: %+v", d)
	}
}

func TestMountingPrecisionOnTakeover(t *testing.T) {
	m := leverPrecision()
	m.GearID, m.ParentID, m.Slot = "", "assembly", ""
	legacy := Takeover{At: day(25), Baseline: []Change{
		{ID: "original", At: m.Start, Moves: []Move{{PartID: m.PartID, ParentID: m.ParentID}}},
		{ID: "removal", At: m.Until, Moves: []Move{{PartID: m.PartID}}},
	}}
	data, err := json.Marshal(Effects{Zone: "UTC", Legacy: &legacy})
	if err != nil {
		t.Fatal(err)
	}
	j := &journal{ops: []Operation{{ID: "takeover", RequestID: "initial", Sequence: 1, At: legacy.At, Kind: "takeover",
		Version: 1, Source: "legacy", Target: Target{"account", "owner"}, Data: data}}}
	_, changes, findings := j.apply(t, m)
	if len(changes) != 1 || len(findings) > 0 {
		t.Fatalf("clarification %+v, findings %+v", changes, findings)
	}
	m.From, m.BikePosition, m.PositionReason = day(5), "", ""
	p, _, findings := j.apply(t, m)
	spans := joinedSpans(p.Timeline.Direct)[m.PartID]
	if len(findings) > 0 || len(spans) != 1 || spans[0].start != m.From || spans[0].end != m.Until ||
		spans[0].place.slot != "" || spans[0].place.parent != "assembly" ||
		!slices.Equal(spans[0].sides, []mountedSide{{day(10), BikeLeft, "precision"}}) {
		t.Fatalf("corrected takeover: %+v, findings %+v", spans, findings)
	}
}

func TestMountingPositionDoesNotSilentlyShortenNeighbour(t *testing.T) {
	j := &journal{}
	j.add("move", "first", day(1), "", moves(`{"partId":"first","gearId":"bike","slot":"custom","bikePosition":"shift_lever_left","positionReason":"mount"}`))
	j.add("move", "second", day(10), "", moves(`{"partId":"first","positionReason":"storage"}`,
		`{"partId":"second","gearId":"bike","slot":"custom","bikePosition":"shift_lever_left","positionReason":"mount"}`))
	m := Mounting{PartID: "second", GearID: "bike", Slot: "custom", Start: day(10), From: day(5)}
	_, changes, findings := j.apply(t, m)
	if len(findings) != 1 || findings[0].Other != "first" || findings[0].Code != MountingOverlap {
		t.Fatalf("unasked shortening: %+v, %+v", changes, findings)
	}
}

// Neither mounting has a prior journal event. Replay enforces local
// capacity even when the period planner had no recorded slot to inspect.
func TestMountingPositionConflictingNewPeriods(t *testing.T) {
	first := Mounting{PartID: "one", GearID: "bike", Slot: "custom", BikePosition: BikeLeft, From: day(1)}
	second := Mounting{PartID: "two", GearID: "bike", Slot: "custom", BikePosition: BikeRight, From: day(10)}
	j := &journal{}
	_, changes, findings := j.apply(t, first, second)
	if len(changes) != 0 || !slices.ContainsFunc(findings, func(f MountingFinding) bool { return !f.Confirmable() && f.Other == first.PartID }) {
		t.Fatalf("silently shortened the first period: %+v, %+v", changes, findings)
	}
}

func TestMountingPairCannotBeSplit(t *testing.T) {
	m := leverPrecision()
	m.Until = time.Time{}
	for _, tc := range []struct {
		name    string
		period  Mounting
		blocked bool
	}{
		{"earlier start of original", Mounting{PartID: "lever", GearID: "bike", Slot: "shift_lever", Start: day(2), From: day(1)}, false},
		{"removal of continuing part", Mounting{PartID: "lever", GearID: "bike", Slot: "shift_lever", Start: day(2), From: day(2), Until: day(15)}, false},
		{"end covering pair", Mounting{PartID: "lever", GearID: "bike", Slot: "shift_lever", Start: day(2), From: day(2), Until: day(10)}, true},
		{"earlier replacement", Mounting{PartID: "replacement", GearID: "bike", Slot: BikeRight, Start: day(10), From: day(8)}, true},
		{"later replacement", Mounting{PartID: "replacement", GearID: "bike", Slot: BikeRight, Start: day(10), From: day(14)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := leverHistory(t, m)
			pair := j.add("move", "replacement", day(10), "", moves(
				`{"partId":"lever","gearId":"bike","slot":"shift_lever","bikePosition":"shift_lever_left","positionReason":"pair"}`,
				`{"partId":"replacement","gearId":"bike","slot":"shift_lever_right","bikePosition":"shift_lever_right","positionReason":"mount"}`))
			p, changes, findings := j.apply(t, tc.period)
			if tc.blocked {
				if len(changes) > 0 || !slices.ContainsFunc(findings, func(f MountingFinding) bool { return !f.Confirmable() && f.OperationID == pair }) {
					t.Fatalf("unresolved pair: %+v, %+v", changes, findings)
				}
			} else if len(changes) == 0 || len(findings) > 0 || len(p.journal.effects[pair].Moves) != 2 {
				t.Fatalf("lost pair: %+v, %+v", changes, findings)
			}
		})
	}
}
