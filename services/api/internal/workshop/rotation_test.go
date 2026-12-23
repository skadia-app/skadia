package workshop

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

func rotationAt(hour int) time.Time {
	return time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
}

func rotationFixture(parts ...string) (RotationInput, []StatusChange) {
	r := gear.Schema.WorkshopCatalog()
	bike := r.Templates["bike"]
	in := RotationInput{
		AsOf: rotationAt(10), Registry: r,
		Groups:      []RotationGroup{{ID: "rotation", GearID: "bike", Position: "chain", MemberIDs: parts, Interval: &RotationInterval{DistanceM, 500000}}},
		Definitions: map[Target]AssemblyDefinition{},
		Parts:       map[string]RotationPartEvidence{},
	}
	var statuses []StatusChange
	for _, id := range []string{"bike", "other"} {
		target := Target{GearTarget, id}
		in.Definitions[target] = AssemblyDefinition{Target: target, TypeKey: "bike", Template: &bike,
			Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}, Numbers: map[string]float64{"bike.speeds": 12}}
		statuses = append(statuses, StatusChange{Target: target, At: rotationAt(0), State: StatusActive})
	}
	for i, id := range parts {
		target := Target{PartTarget, id}
		in.Definitions[target] = AssemblyDefinition{Target: target, TypeKey: "bike.chain", Numbers: map[string]float64{"bike.speeds": 12}}
		in.Parts[id] = RotationPartEvidence{Number: int64(i + 1)}
		statuses = append(statuses, StatusChange{Target: target, At: rotationAt(0), State: StatusNew})
	}
	return in, statuses
}

func rotationMount(id, equipment string) Move {
	return Move{PartID: id, GearID: equipment, Slot: "chain", Exclusive: true}
}

func rotationFact(hour int, equipment string, distance float64) Assignment {
	return Assignment{ActivityID: fmt.Sprint(hour), GearID: equipment, StartedAt: rotationAt(hour), DistanceM: &distance,
		MovingTimeS: new(int64(120)), ElapsedTimeS: new(int64(180)), ElevationGainM: new(200.), ElevationLossM: new(80.)}
}

func rotationProject(t *testing.T, in *RotationInput, changes []Change, statuses []StatusChange, assignments []Assignment) []RotationView {
	t.Helper()
	var err error
	in.Timeline, err = BuildTimeline(changes)
	if err != nil {
		t.Fatal(err)
	}
	in.Lifecycle, err = BuildLifecycle(in.Timeline, statuses)
	if err != nil {
		t.Fatal(err)
	}
	checked, _ := in.Lifecycle.CheckAssignments(assignments)
	uses, err := ResolveUsage(checked, in.Timeline.Effective)
	if err != nil {
		t.Fatal(err)
	}
	in.Usage = NewUsageIndex(uses, time.UTC)
	return rotationViews(t, *in)
}

func rotationViews(t *testing.T, in RotationInput) []RotationView {
	t.Helper()
	views, err := ProjectRotations(in)
	if err != nil {
		t.Fatal(err)
	}
	return views
}

func TestRotationOnlyCurrentInstallationTriggersNotice(t *testing.T) {
	in, statuses := rotationFixture("a", "b", "c")
	in.Groups[0].Order = []string{"a", "c", "b"}
	changes := []Change{
		{ID: "a1", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}},
		{ID: "b1", At: rotationAt(3), Moves: []Move{{PartID: "a"}, rotationMount("b", "bike")}},
		{ID: "a2", At: rotationAt(5), Moves: []Move{{PartID: "b"}, rotationMount("a", "bike")}},
	}
	assignments := []Assignment{rotationFact(1, "bike", 100000), rotationFact(3, "bike", 40000), rotationFact(5, "bike", 20000)}
	view := rotationProject(t, &in, changes, statuses, assignments)[0]
	a, b, c := view.Rows[0], view.Rows[1], view.Rows[2]
	if view.ActivePartID != "a" || view.NextPartID != "c" || view.NextAction != "replace" || view.LastMountedPartID != "b" {
		t.Fatalf("group = %+v", view)
	}
	if a.Installation.Start != rotationAt(5) || a.InstallUsage[DistanceM].Minimum != 20000 || a.Lifetime[DistanceM].Minimum != 120000 ||
		b.Installation.End != rotationAt(5) || b.InstallUsage[DistanceM].Minimum != 40000 || b.Lifetime[DistanceM].Minimum != 40000 ||
		c.Installation != nil || c.State != "neverMounted" || c.Lifetime[DistanceM].Value != 0 {
		t.Fatalf("rows = %+v", view.Rows)
	}

	// A recorded limit on elapsed time is due by moving time.
	for _, tc := range []struct {
		metric Metric
		amount float64
	}{
		{DistanceM, 20000}, {MovingTimeS, 120}, {ElapsedTimeS, 120}, {ElevationGainM, 200}, {ElevationLossM, 80},
	} {
		in.Groups[0].Interval = &RotationInterval{tc.metric, tc.amount}
		row := rotationViews(t, in)[0].Rows[0]
		if got := row.Progress; !got.Due || got.Fraction != 1 || got.Overrun != 0 || got.Remaining == nil || *got.Remaining != 0 {
			t.Errorf("%s exact due = %+v", tc.metric, got)
		}
	}
	in.Groups[0].Interval = &RotationInterval{DistanceM, 18000}
	view = rotationViews(t, in)[0]
	if got := view.Rows[0].Progress; !got.Due || got.Overrun != 2000 || got.Fraction != 1 {
		t.Errorf("overdue = %+v", got)
	}
	if got := view.Rows[1].Progress; got.Due || got.Unclear || got.Remaining != nil || got.Overrun != 0 || got.Fraction != 1 {
		t.Errorf("stored comparison = %+v", got)
	}
	in.Groups[0].Interval = nil
	a = rotationViews(t, in)[0].Rows[0]
	if a.Progress != nil || a.InstallUsage[DistanceM].Minimum != 20000 || a.Installation.Start != rotationAt(5) {
		t.Errorf("unchanged mount without interval = %+v", a)
	}
}

func TestRotationOpeningEvidenceAndIntervalPreview(t *testing.T) {
	in, statuses := rotationFixture("chain")
	target := Target{PartTarget, "chain"}
	in.Parts["chain"] = RotationPartEvidence{Number: 17, Openings: map[Metric]Opening{
		DistanceM: {Target: target, At: rotationAt(4), Value: 500000, Source: "recorded"},
	}}
	in.Groups[0].Interval = &RotationInterval{DistanceM, 100000}
	mount := []Change{{ID: "mount", At: rotationAt(1), Moves: []Move{rotationMount("chain", "bike")}}}
	after := rotationFact(4, "bike", 60000)
	before := rotationFact(2, "bike", 25000)
	conflict := rotationFact(3, "bike", 15000)
	for _, tc := range []struct {
		name      string
		confirmed bool
		facts     []Assignment
		want      float64
		unclear   bool
		conflict  bool
	}{
		{"unconfirmed", false, []Assignment{after}, 60000, true, false},
		{"confirmed", true, []Assignment{after}, 95000, false, false},
		{"covered import", true, []Assignment{before, after}, 95000, false, false},
		{"conflicting import", true, []Assignment{before, conflict, after}, 100000, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.SpanEvidence = func(s Span) RotationSpanEvidence {
				if s.PartID != "chain" || s.Start != rotationAt(1) || !s.End.IsZero() {
					t.Fatalf("unexpected installation %+v", s)
				}
				if !tc.confirmed {
					return RotationSpanEvidence{}
				}
				return RotationSpanEvidence{Confirmed: map[Metric]float64{DistanceM: 35000}}
			}
			view := rotationProject(t, &in, mount, statuses, tc.facts)[0]
			a := view.Rows[0]
			if a.Lifetime[DistanceM].Value != 560000 || a.Progress.Minimum != tc.want || a.Progress.Unclear != tc.unclear ||
				a.InstallUsage[DistanceM].Conflict != tc.conflict || a.Progress.Due != (tc.want >= 100000) {
				t.Fatalf("row=%+v progress=%+v", a, a.Progress)
			}
		})
	}
}

func TestRotationSuggestionsAvailabilityAndManualConfirmation(t *testing.T) {
	in, statuses := rotationFixture("a", "b", "c", "d", "e", "f")
	part := func(id string) Target { return Target{PartTarget, id} }
	statuses = append(statuses, StatusChange{Target: part("f"), At: rotationAt(2), State: StatusRetired})
	in.Groups[0].Order = []string{"a", "b", "c", "d", "e", "f"}
	in.Measurements = []MeasurementStatus{{Target: part("b"), Key: "wear", Warning: true}}
	c := in.Definitions[part("c")]
	c.Numbers = nil
	in.Definitions[part("c")] = c
	d := in.Definitions[part("d")]
	d.Numbers = map[string]float64{"bike.speeds": 11}
	in.Definitions[part("d")] = d
	changes := []Change{
		{ID: "mount", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}},
		{ID: "remove", At: rotationAt(2), Moves: []Move{{PartID: "a"}}},
	}
	view := rotationProject(t, &in, changes, statuses, nil)[0]
	if view.NextPartID != "e" || view.NextAction != "mount" || view.LastMountedPartID != "a" || view.ActivePartID != "" {
		t.Fatalf("suggestion = %+v", view)
	}
	want := []RotationCandidate{
		{Selectable: true}, {Selectable: true, Confirmations: []string{"wearWarning"}},
		{Selectable: true, Confirmations: []string{"unknownSpeed"}},
		{Reasons: []string{"incompatibleSpeed"}}, {Selectable: true}, {Reasons: []string{"retired"}},
	}
	for i, row := range view.Rows {
		got := row.Candidate
		if row.MeasurementKey != "chain_elongation" || got.Selectable != want[i].Selectable ||
			!slices.Equal(got.Confirmations, want[i].Confirmations) || !slices.Equal(got.Reasons, want[i].Reasons) {
			t.Errorf("%q candidate = %+v, want %+v", row.PartID, got, want[i])
		}
	}
	// The oldest storage timestamp takes precedence over part number.
	in.Groups[0].Order = nil
	in.Measurements = nil
	in.Parts["e"] = RotationPartEvidence{Number: 1}
	view = rotationViews(t, in)[0]
	if view.NextPartID != "e" {
		t.Errorf("numeric tie break = %q", view.NextPartID)
	}
	in.Parts["a"] = RotationPartEvidence{Number: 1}
	in.Parts["e"] = RotationPartEvidence{Number: 4}
	view = rotationViews(t, in)[0]
	if view.NextPartID != "b" {
		t.Errorf("oldest stored selection = %q", view.NextPartID)
	}
	in.Groups[0].Order = []string{"b", "a", "c", "d", "e", "f"}
	in.Measurements = []MeasurementStatus{{Target: part("e"), Key: "wear", Warning: true}}
	view = rotationViews(t, in)[0]
	if view.NextPartID != "b" {
		t.Errorf("wraparound suggestion = %q", view.NextPartID)
	}
}

func TestRotationTracksTransfersAndPausesForOutsider(t *testing.T) {
	in, statuses := rotationFixture("a", "b", "other-chain")
	in.Groups[0].MemberIDs = []string{"a", "b"}
	in.Groups = append(in.Groups, RotationGroup{ID: "other-rotation", GearID: "other", Position: "chain", MemberIDs: []string{"other-chain"}})
	changes := []Change{
		{ID: "mount", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}},
		{ID: "transfer", At: rotationAt(2), Moves: []Move{rotationMount("a", "other"), rotationMount("other-chain", "bike")}},
	}
	facts := []Assignment{rotationFact(1, "bike", 100000), rotationFact(2, "other", 40000), rotationFact(3, "bike", 30000)}
	views := rotationProject(t, &in, changes, statuses, facts)
	view := views[0]
	a := view.Rows[0]
	if !view.Paused || view.ActivePartID != "" || view.OccupantPartID != "other-chain" || view.OccupantGroupID != "other-rotation" || !view.CanEnrollOccupant ||
		a.State != "mountedElsewhere" || a.Candidate.Selectable || a.InstallUsage[DistanceM].Value != 100000 || a.Lifetime[DistanceM].Value != 140000 ||
		views[1].OccupantPartID != "a" || views[1].ActivePartID != "" {
		t.Fatalf("groups = %+v", views)
	}
	in.AsOf = rotationAt(1)
	if view := rotationViews(t, in)[0]; view.Paused || view.ActivePartID != "a" || !view.Rows[0].Installation.End.IsZero() || view.Rows[0].Lifetime[DistanceM].Value != 100000 {
		t.Errorf("past mount = %+v", view)
	}
}

func TestRotationGroupChangeKeepsMembershipExplicit(t *testing.T) {
	in, _ := rotationFixture("a", "b")
	original := in.Groups[0]
	original.Order = []string{"b", "a"}
	in.Groups[0] = original
	change := RotationChange{Kind: SetRotation, Group: RotationGroup{ID: "other", GearID: "other", Position: "chain", MemberIDs: []string{"a"}}}
	if err := ValidateRotationGroup(in.Registry, in.Definitions, change.Group); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanRotationChange(in.Groups, change)
	if err != nil || !slices.Equal(plan.Transfers, []RotationTransfer{{"a", "rotation", "other"}}) {
		t.Fatalf("plan %+v, error %v", plan, err)
	}
	if !slices.Equal(in.Groups[0].MemberIDs, []string{"a", "b"}) ||
		!slices.Equal(plan.Groups[0].Order, []string{"b"}) || !slices.Equal(plan.Groups[1].MemberIDs, []string{"a"}) {
		t.Fatalf("planned %+v", plan.Groups)
	}
	plan, err = PlanRotationChange(plan.Groups, RotationChange{Kind: DissolveRotation, Group: RotationGroup{ID: "other"}})
	if err != nil || len(plan.Groups) != 1 || plan.Groups[0].ID != "rotation" {
		t.Fatalf("dissolved %+v, error %v", plan, err)
	}
	for _, invalid := range []RotationGroup{
		{ID: "clash", GearID: "bike", Position: "chain"},
		{ID: "rotation", GearID: "other", Position: "chain"},
		{ID: "rotation", GearID: "bike", Position: "chain", Interval: &RotationInterval{Uses, 2}},
		{ID: "rotation", GearID: "bike", Position: "chain", Interval: &RotationInterval{DistanceM, 0}},
		{ID: "rotation", GearID: "bike", Position: "chain", MemberIDs: []string{"a", "b"}, Order: []string{"b"}},
	} {
		if _, err := PlanRotationChange(in.Groups, RotationChange{Kind: SetRotation, Group: invalid}); err == nil {
			t.Errorf("accepted invalid rotation group %+v", invalid)
		}
	}
}

func TestRotationGearStoragePausesWithoutResettingMount(t *testing.T) {
	in, statuses := rotationFixture("a")
	statuses = append(statuses, StatusChange{Target: Target{GearTarget, "bike"}, At: rotationAt(2), State: StatusStored},
		StatusChange{Target: Target{GearTarget, "bike"}, At: rotationAt(4), State: StatusActive})
	in.AsOf = rotationAt(3)
	changes := []Change{{ID: "mount", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}}}
	facts := []Assignment{rotationFact(1, "bike", 383000), rotationFact(4, "bike", 137000)}
	view := rotationProject(t, &in, changes, statuses, facts)[0]
	if remaining := view.Rows[0].Progress.Remaining; !view.Paused || view.ActivePartID != "a" || remaining == nil || *remaining != 117000 {
		t.Fatalf("stored gear %+v, progress %+v", view, view.Rows[0].Progress)
	}
	in.AsOf = rotationAt(5)
	view = rotationViews(t, in)[0]
	row := view.Rows[0]
	if view.Paused || row.Installation.Start != rotationAt(1) || row.Progress.Overrun != 20000 || !row.Progress.Due {
		t.Fatalf("reactivated gear %+v, progress %+v", view, row.Progress)
	}
	raw, err := json.Marshal(view)
	if err != nil || !strings.Contains(string(raw), `"memberIds":["a"]`) || !strings.Contains(string(raw), `"measurementKey":"chain_elongation"`) ||
		!strings.Contains(string(raw), `"remaining":0`) || strings.Contains(string(raw), `"Value"`) {
		t.Fatalf("JSON %s, error %v", raw, err)
	}
}

func TestRotationPreservesUnknownStartAndCountsCurrentEvidence(t *testing.T) {
	in, statuses := rotationFixture("chain")
	in.SpanEvidence = func(span Span) RotationSpanEvidence {
		return RotationSpanEvidence{StartUnknown: span.Start.Equal(rotationAt(4))}
	}
	changes := []Change{
		{ID: "original", At: rotationAt(1), Moves: []Move{rotationMount("chain", "bike")}},
		{ID: "remove", At: rotationAt(2), Moves: []Move{{PartID: "chain"}}},
		{ID: "known-from", At: rotationAt(4), Moves: []Move{rotationMount("chain", "bike")}},
	}
	assignments := []Assignment{rotationFact(1, "bike", 383000), rotationFact(5, "bike", 342000)}
	row := rotationProject(t, &in, changes, statuses, assignments)[0].Rows[0]
	if !row.StartUnknown || row.Lifetime[DistanceM].Minimum != 725000 || row.Progress.Minimum != 342000 ||
		!row.Progress.Unclear || row.Progress.Complete || row.Progress.Remaining != nil {
		t.Fatalf("known lower bound %+v, progress %+v", row, row.Progress)
	}
	in.SpanEvidence = nil
	row = rotationViews(t, in)[0].Rows[0]
	if row.StartUnknown || !row.Progress.Complete || row.Progress.Remaining == nil || *row.Progress.Remaining != 158000 {
		t.Fatalf("known remaining %+v, progress %+v", row, row.Progress)
	}
}

func TestRotationSeparateDrivePositionsAndConditionalAlternatives(t *testing.T) {
	in, statuses := rotationFixture("a", "b", "c")
	in.Groups[0].MemberIDs = []string{"a", "b"}
	target := Target{GearTarget, "bike"}
	drive := in.Definitions[target]
	template := *drive.Template
	second, _ := template.Slot("chain")
	second.Key = "second-chain"
	second.Alternative = ""
	template.Slots = append(slices.Clone(template.Slots), second)
	drive.Template = &template
	in.Definitions[target] = drive
	in.Groups = append(in.Groups, RotationGroup{ID: "second", GearID: "bike", Position: second.Key, MemberIDs: []string{"c"}})
	for _, group := range in.Groups {
		if err := ValidateRotationGroup(in.Registry, in.Definitions, group); err != nil {
			t.Fatal(err)
		}
	}
	changes := []Change{{ID: "install", At: rotationAt(1), Moves: []Move{
		{PartID: "belt", GearID: "bike", Slot: "belt", Exclusive: true},
		{PartID: "c", GearID: "bike", Slot: second.Key, Exclusive: true},
	}}}
	views := rotationProject(t, &in, changes, statuses, []Assignment{rotationFact(2, "bike", 30000)})
	if views[0].NextPartID != "" || !views[0].Paused || views[0].Rows[0].Candidate.Selectable ||
		views[1].ActivePartID != "c" || views[1].Paused || views[1].Rows[0].InstallUsage[DistanceM].Value != 30000 {
		t.Fatalf("separate drives %+v", views)
	}
}

func TestRotationChecksGearWithoutLayoutAgainstItsType(t *testing.T) {
	in, statuses := rotationFixture("fits", "narrow")
	bike := in.Definitions[Target{GearTarget, "bike"}]
	bike.Template = nil
	in.Definitions[bike.Target] = bike
	narrow := in.Definitions[Target{PartTarget, "narrow"}]
	narrow.Numbers = map[string]float64{"bike.speeds": 11}
	in.Definitions[narrow.Target] = narrow
	if err := ValidateRotationGroup(in.Registry, in.Definitions, in.Groups[0]); err != nil {
		t.Fatal(err)
	}
	rows := rotationProject(t, &in, nil, statuses, nil)[0].Rows
	if !rows[0].Candidate.Selectable || !slices.Equal(rows[1].Candidate.Reasons, []string{"incompatibleSpeed"}) {
		t.Fatalf("candidates %+v, %+v", rows[0].Candidate, rows[1].Candidate)
	}
	if in.Definitions[bike.Target].Template != nil {
		t.Fatal("recorded definition received a layout")
	}
}

// A layout the account adds, such as a copy of the shared one, leaves gear
// that relies on the shared layout of its type as it is.
func TestRotationKeepsTheSharedLayoutBesidesPersonalOnes(t *testing.T) {
	in, statuses := rotationFixture("a", "b")
	bike := Target{GearTarget, "bike"}
	d := in.Definitions[bike]
	d.Template = nil
	in.Definitions[bike] = d
	own := in.Registry.Templates["bike"]
	own.Key = "personal.copy"
	own.Slots = nil
	in.Registry.Templates = maps.Clone(in.Registry.Templates)
	in.Registry.Templates[own.Key] = own
	view := rotationProject(t, &in, []Change{{ID: "m", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}}}, statuses, nil)[0]
	if view.Paused || view.NextPartID != "b" {
		t.Fatalf("paused = %v, next = %q", view.Paused, view.NextPartID)
	}
	delete(in.Registry.Templates, "bike")
	if l, ok := catalogLayout(in.Registry, d); !ok || l.Key != own.Key {
		t.Fatalf("layout of a type without a shared one = %q", l.Key)
	}
}

// Only confirmed parts of the right type, in stock or at the group's gear,
// join a rotation; the number of speeds decides whether they fit.
func TestRotationChecksPartsThatJoin(t *testing.T) {
	ids := []string{"fits", "here", "narrow", "blank", "away", "nested", "gone", "elsewhere", "pedals"}
	in, statuses := rotationFixture(ids...)
	set := func(id string, edit func(*AssemblyDefinition)) {
		d := in.Definitions[Target{PartTarget, id}]
		edit(&d)
		in.Definitions[d.Target] = d
	}
	set("narrow", func(d *AssemblyDefinition) { d.Numbers = map[string]float64{"bike.speeds": 11} })
	set("blank", func(d *AssemblyDefinition) { d.Numbers = nil })
	set("pedals", func(d *AssemblyDefinition) { d.TypeKey = "bike.pedals" })
	statuses = append(statuses, StatusChange{Target: Target{PartTarget, "gone"}, At: rotationAt(2), State: StatusRetired},
		StatusChange{Target: Target{PartTarget, "elsewhere"}, At: rotationAt(2), State: StatusUnknown, GearID: "other"})
	rotationProject(t, &in, []Change{{ID: "mounts", At: rotationAt(1), Moves: []Move{
		rotationMount("here", "bike"), rotationMount("away", "other"), {PartID: "nested", ParentID: "box"},
	}}}, statuses, nil)
	boundary := RotationBoundary{At: rotationAt(3), Registry: in.Registry, Definitions: in.Definitions, Lifecycle: in.Lifecycle}
	group := in.Groups[0]
	group.MemberIDs = append(ids, "unconfirmed")
	want := map[string]string{"narrow": "incompatibleSpeed", "blank": "unknownSpeed", "away": "rotationMountedElsewhere", "nested": "rotationInAssembly",
		"gone": "rotationRetired", "elsewhere": "rotationMountedElsewhere", "pedals": "incompatibleType", "unconfirmed": "rotationUnconfirmed"}
	got := map[string]string{}
	for _, i := range checkRotationJoins(boundary, group, group.MemberIDs) {
		if got[i.PartID] != "" || i.Blocking != (i.Code != "unknownSpeed") {
			t.Errorf("finding %+v", i)
		}
		got[i.PartID] = i.Code
	}
	if !maps.Equal(got, want) {
		t.Fatalf("findings %v, want %v", got, want)
	}
	if again := checkRotationJoins(boundary, group, []string{"fits"}); len(again) != 0 {
		t.Fatalf("existing members checked again %+v", again)
	}
	// Without a number at the gear, the mounted chain states the drive.
	bike := in.Definitions[Target{GearTarget, "bike"}]
	bike.Numbers = nil
	in.Definitions[bike.Target] = bike
	group.MemberIDs = []string{"here", "narrow"}
	issues := checkRotationJoins(boundary, group, []string{"narrow"})
	if len(issues) != 1 || issues[0].Code != "incompatibleSpeed" || issues[0].Speeds != 11 || issues[0].DriveSpeeds != 12 {
		t.Fatalf("against the mounted chain %+v", issues)
	}
}

// Chains that agreed on their speeds when they joined are suggested without
// another question, although the gear itself records no number.
func TestRotationRunsTheSpeedsOfItsMembers(t *testing.T) {
	in, statuses := rotationFixture("a", "b", "c")
	bike := in.Definitions[Target{GearTarget, "bike"}]
	bike.Numbers, bike.Options = nil, nil
	in.Definitions[bike.Target] = bike
	c := in.Definitions[Target{PartTarget, "c"}]
	c.Numbers = nil
	in.Definitions[c.Target] = c
	mount := []Change{{ID: "mount", At: rotationAt(1), Moves: []Move{rotationMount("a", "bike")}}}
	view := rotationProject(t, &in, mount, statuses, nil)[0]
	if view.NextPartID != "b" || !slices.Equal(view.Rows[2].Candidate.Confirmations, []string{"unknownSpeed"}) {
		t.Fatalf("next %q, rows %+v", view.NextPartID, view.Rows)
	}
	b := in.Definitions[Target{PartTarget, "b"}]
	b.Numbers = map[string]float64{"bike.speeds": 11}
	in.Definitions[b.Target] = b
	if row := rotationViews(t, in)[0].Rows[1]; !slices.Equal(row.Candidate.Reasons, []string{"incompatibleSpeed"}) {
		t.Fatalf("other speed %+v", row.Candidate)
	}
}
