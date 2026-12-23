package workshop

import (
	"encoding/json"
	"testing"
)

func TestWorkshopTakeoverSurvivesRestore(t *testing.T) {
	part := legacyItem("old-part", "old-bike", "front")
	part.Values = map[Metric]*float64{DistanceM: new(35000.0)}
	report, _ := legacyReport(t, LegacyEvidence{Items: []LegacyItem{legacyItem("old-bike", "", ""), part},
		Costs: []LegacyCost{{Record: LegacyReference{"gear_components", "old-part"}, PartID: "old-part", Hundredths: 205}}})
	data, err := json.Marshal(Effects{Legacy: &report.Takeover, Zone: "Europe/Berlin"})
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{Kind: "takeover", ID: "initial", RequestID: "r", Sequence: 1, Source: "legacy", At: report.At, Version: 1, Target: Target{"account", "old-owner"}, Data: data}
	mapped, err := RemapOperation(op, func(kind, id string) (string, error) { return "new-" + id, nil })
	if err != nil {
		t.Fatal(err)
	}
	p, err := Replay([]Operation{mapped})
	if err != nil {
		t.Fatal(err)
	}
	target := Target{PartTarget, "new-old-part"}
	if p.Legacy == nil || p.Legacy.Evidence.Costs[0].Record.ID != target.ID || p.Zone != "Europe/Berlin" ||
		!p.Lifecycle.At(target, report.At).Active || p.Openings[target][DistanceM].Value != 35000 || p.Timeline.Effective[0].GearID != "new-old-bike" {
		t.Fatalf("projection %+v", p)
	}
	cancellation := Operation{Kind: "cancel", ID: "undo", RequestID: "r2", Sequence: 2, Source: "manual", At: report.At, Version: 1, Target: mapped.Target, Data: json.RawMessage(`{}`), Supersedes: mapped.ID}
	if _, err := Replay([]Operation{mapped, cancellation}); err == nil {
		t.Fatal("removed takeover evidence")
	}

	opening := Operation{Kind: "opening", ID: "opening", RequestID: "r2", Sequence: 2, Source: "manual", At: report.At, Version: 1, Target: target, Data: json.RawMessage(`{"balances":{"distance_m":48000}}`)}
	replaced, err := Replay([]Operation{mapped, opening})
	if err != nil || replaced.Openings[target][DistanceM].Value != 48000 || replaced.Legacy.Openings[0].Value != 35000 {
		t.Fatalf("opening replacement: %v %+v", err, replaced.Openings)
	}
	cancellation.Target, cancellation.Supersedes, cancellation.Sequence = target, opening.ID, 3
	restored, err := Replay([]Operation{mapped, opening, cancellation})
	if err != nil || restored.Openings[target][DistanceM].Value != 35000 {
		t.Fatalf("restored opening: %v %+v", err, restored.Openings)
	}
}
