package workshop

import (
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func TestConversionCatalogKeys(t *testing.T) {
	c, err := gear.MergePersonalCatalog(gear.Schema, gear.PersonalCatalog{
		GearTypes:      []gear.GearType{{Key: "personal.chain", ParentKey: "bike.road", LabelDE: "Kette"}},
		ComponentTypes: []gear.ComponentType{{Key: "personal.spare", ParentKey: "bike.chain", LabelDE: "Kette"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"personal.chain": "", "personal.spare": "componentOnly", "bike.chain": "componentOnly",
		"bike.consumable.tire_sealant": "", "bike.road": "", "bike.chain.example": "unknown", "e_bike": ""} {
		if got := ClassifyGearType(c, key); got != want {
			t.Errorf("%s: got %q want %q", key, got, want)
		}
	}
	both := gear.AccountCatalog{GearSchema: gear.Schema}
	both.GearTypes = slices.Concat(both.GearTypes, []gear.GearType{{Key: "bike.chain"}})
	if ClassifyGearType(both, "bike.chain") != "ambiguous" {
		t.Fatal("overlapping type bypassed review")
	}
}

func TestConversionLinkUsesOneOpeningAndService(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	source, target := Target{GearTarget, "old"}, Target{PartTarget, "part"}
	v := Conversion{SourceGearID: "old", SourceTypeKey: "bike.chain", Action: "link", PartID: "part", ConfirmIdentity: true}
	p := Projection{Openings: map[Target]map[Metric]Opening{
		source: {DistanceM: {Target: source, At: at, Source: "legacy", Value: 300000}}, target: {DistanceM: {Target: target, At: at, Source: "manual", Value: 320000}}}}
	if err := v.ApplyOpenings(&p); err == nil {
		t.Fatal("implicitly selected one balance")
	}
	v.OpeningChoices = map[Metric]string{DistanceM: "target"}
	if err := v.ApplyOpenings(&p); err != nil {
		t.Fatal(err)
	}
	if p.Openings[source] != nil || p.Openings[target][DistanceM].Value != 320000 {
		t.Fatal("opening not transferred")
	}
	rows := []Assignment{
		{GearID: "old", ActivityID: "ride", StartedAt: at, DistanceM: new(30000.)},
		{GearID: "bike", ActivityID: "ride", StartedAt: at, DistanceM: new(30000.)},
	}
	spans := []Span{{GearID: "bike", PartID: "part", Position: "drive", Start: at}}
	uses, err := ResolveUsage(rows, spans)
	if err != nil {
		t.Fatal(err)
	}
	if issues := v.CheckActivities(nil, uses); len(issues) > 0 {
		t.Fatal(issues)
	}
	counts, err := NewUsageIndex(uses, time.UTC).Counters(CounterQuery{Target: target, Mode: Lifetime, Openings: p.Openings[target]})
	if err != nil || counts[DistanceM].Value != 350000 {
		t.Fatalf("counters %v %v", counts, err)
	}
	old := ConversionEvent{Record: LegacyReference{"operation", "old-service"}, Target: source, Kind: "service", At: at, Hundredths: new(int64(4000)), Currency: "EUR", DocumentIDs: []string{"doc1"}}
	current := old
	current.Record.ID = "current-service"
	current.Target = target
	current.DocumentIDs = []string{"doc2"}
	events := []ConversionEvent{old, current}
	if _, issues := v.MergeEvents(events); len(issues) != 1 {
		t.Fatalf("missing suspected duplicate: %v", issues)
	}
	v.EventChoices = []ConversionChoice{{Source: old.Record, Target: current.Record, Decision: "same"}}
	resolved, issues := v.MergeEvents(events)
	if len(issues) != 0 || len(resolved) != 1 || *resolved[0].Hundredths != 4000 || !slices.Equal(resolved[0].DocumentIDs, []string{"doc1", "doc2"}) {
		t.Fatalf("lost evidence: %+v %+v", resolved, issues)
	}
	v.EventChoices[0].Decision = "separate"
	if got, issues := v.MergeEvents(events); len(issues) > 0 || len(got) != 2 {
		t.Fatalf("separate services merged: %+v %+v", got, issues)
	}
}

func TestConversionActivityEvidence(t *testing.T) {
	v := Conversion{SourceGearID: "g", Action: "convert", PartID: "p"}
	at := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	rows := []Assignment{{GearID: "g", StartedAt: at, ActivityID: "lost"},
		{GearID: "g", StartedAt: at, ActivityID: "conflict", DistanceMOverride: new(999.)},
		{GearID: "bike", StartedAt: at, ActivityID: "conflict"}, {GearID: "bike", StartedAt: at, ActivityID: "extra"}}
	uses, err := ResolveUsage(rows, []Span{{GearID: "bike", PartID: "p", Start: at}})
	if err != nil {
		t.Fatal(err)
	}
	issues := v.CheckActivities(nil, uses)
	if len(issues) != 3 {
		t.Fatalf("expected one issue per activity: %+v", issues)
	}
	v.AdditionalActivities = []string{"extra"}
	if issues := v.CheckActivities(nil, uses); len(issues) != 2 {
		t.Fatalf("unresolved conflict bypassed: %+v", issues)
	}
}

func TestConversionPreservesChildrenAndDisplacedIntervals(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	before := []Change{{ID: "attach", At: at, Moves: []Move{{PartID: "wheel", GearID: "bike", Slot: "front"}, {PartID: "tire", GearID: "old", Slot: "rim"}}}}
	timeline, err := BuildTimeline(before)
	if err != nil {
		t.Fatal(err)
	}
	v := Conversion{Action: "link", PartID: "wheel", ConfirmIdentity: true, SourceGearID: "old", SourceTypeKey: "bike.wheel"}
	changed := slices.Clone(before)
	changed = append(changed, Change{ID: "move", At: at.Add(time.Hour), Moves: []Move{{PartID: "wheel", GearID: "second", Slot: "rear"}}})
	projected, err := BuildTimeline(changed)
	if err != nil {
		t.Fatal(err)
	}
	if issues := v.CheckMounts(timeline, projected); len(issues) != 2 {
		t.Fatalf("missing child or interval review %+v", issues)
	}
	v.ChildIDs = []string{"tire"}
	for _, s := range timeline.Effective {
		if s.PartID == "wheel" {
			v.ReplacedMounts = []Span{s}
		}
	}
	if issues := v.CheckMounts(timeline, projected); len(issues) != 0 {
		t.Fatal(issues)
	}
	v.TransferChildren(changed)
	result, err := BuildTimeline(changed)
	if err != nil || len(result.Effective) != 4 || before[0].Moves[1].GearID != "old" || changed[0].Moves[1].ParentID != "wheel" {
		t.Fatalf("unexpected transfer %+v %v", result, err)
	}
	v.Assignments = []ConversionAssignment{{OriginalID: "source-record", ActivityID: "ride", RoleKey: "primary"}}
	v.DocumentIDs = []string{"receipt"}
	if err := v.Validate(Target{GearTarget, "old"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Remap(func(kind, id string) (string, error) { return kind + "-" + id, nil }); err != nil {
		t.Fatal(err)
	}
	if v.SourceGearID != "gear-old" || v.PartID != "part-wheel" || v.ChildIDs[0] != "part-tire" || v.ReplacedMounts[0].GearID != "gear-bike" || v.Assignments[0].ActivityID != "activity-ride" || v.Assignments[0].OriginalID != "source-record" || v.DocumentIDs[0] != "gear_documents-receipt" {
		t.Fatalf("invalid restore %+v", v)
	}
}
