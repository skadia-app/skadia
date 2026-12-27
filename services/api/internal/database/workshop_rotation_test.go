package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopRotationLegacyReadUsesEffectiveMountAndOwnUsage(t *testing.T) {
	const gearID = "bike"
	partA, partB := workshopPart("a"), workshopPart("b")
	equipment := workshopGear(gearID)
	takeover := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := takeover.Add(time.Hour)
	mounts := []workshop.Change{{
		ID: "baseline", At: takeover, Moves: []workshop.Move{{PartID: partB.ID, GearID: gearID, Slot: "chain", Exclusive: true}},
	}}
	timeline, err := workshop.BuildTimeline(mounts)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := workshop.BuildLifecycle(timeline, []workshop.StatusChange{
		{Target: equipment, At: takeover, State: workshop.StatusActive},
		{Target: partA, At: takeover, State: workshop.StatusStored},
		{Target: partB, At: takeover, State: workshop.StatusStored},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := workshop.Projection{Timeline: timeline, Lifecycle: lifecycle,
		Legacy: &workshop.Takeover{At: takeover, Baseline: mounts, Evidence: workshop.LegacyEvidence{
			Items: []workshop.LegacyItem{{Target: partA}, {Target: partB}},
			Members: []workshop.LegacyMember{
				{ID: "old-a", GroupID: "rotation", PartID: partA.ID, Active: new(true)},
				{ID: "old-b", GroupID: "rotation", PartID: partB.ID, Active: new(false), Values: map[workshop.Metric]*float64{workshop.DistanceM: new(999999.)}},
			},
		}},
		Openings: map[workshop.Target]map[workshop.Metric]workshop.Opening{
			partB: {workshop.DistanceM: {Target: partB, Value: 500000, At: takeover, Source: "gear_components", Estimated: true}},
		},
	}
	s := workshopSnapshot{
		owner: "owner", projection: p,
		byTarget: map[workshop.Target]WorkshopItem{
			partA: {Target: partA, Number: 1, Name: "A"},
			partB: {Target: partB, Number: 2, Name: "B"},
		},
		assignments: []workshop.Assignment{{
			ActivityID: "ride", GearID: gearID, StartedAt: now, DistanceM: new(60000.),
		}},
	}
	registry := gear.Schema.WorkshopCatalog()
	template := registry.Templates["bike"]
	definitions := map[workshop.Target]workshop.AssemblyDefinition{
		equipment: {Target: equipment, TypeKey: "bike", Template: &template,
			Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}, Numbers: map[string]float64{"bike.speeds": 12}},
		partA: {Target: partA, TypeKey: "bike.chain", Numbers: map[string]float64{"bike.speeds": 12}},
		partB: {Target: partB, TypeKey: "bike.chain", Numbers: map[string]float64{"bike.speeds": 12}},
	}
	s.projection.Definitions = definitions
	s.projection.Rotations = []workshop.RotationGroup{{
		ID: "rotation", Name: "Road", GearID: gearID, Position: "chain", Legacy: true,
		MemberIDs: []string{partA.ID, partB.ID}, Order: []string{partA.ID, partB.ID},
		Interval: &workshop.RotationInterval{Metric: workshop.DistanceM, Limit: 500000},
	}}
	u, err := s.usage(s.projection)
	if err != nil {
		t.Fatal(err)
	}
	x := workshopSelection{workshopSnapshot: &s, registry: registry, usage: u, v: &WorkshopView{Now: now}}
	views, err := x.rotationViews(nil)
	if err != nil || len(views) != 1 || views[0].ActivePartID != partB.ID {
		t.Fatalf("rotation views = %+v, %v", views, err)
	}
	b := views[0].Rows[0]
	if !b.StartUnknown || b.Progress.Complete || !b.Progress.Unclear ||
		b.Progress.Minimum != 60000 || b.Lifetime[workshop.DistanceM].Value != 560000 {
		t.Fatalf("mounted member = %+v", b)
	}
	legacy, err := s.legacyRotation(gearID, views)
	if err != nil || legacy == nil || legacy.Members[0].IsActive || !legacy.Members[1].IsActive ||
		legacy.Members[1].ID != "old-b" || legacy.Members[1].TotalDistanceM != 560000 ||
		*legacy.SwapIntervalKM != 500 || *legacy.SwapIntervalValue != 500000 {
		t.Fatalf("legacy read = %+v, %v", legacy, err)
	}
	second := workshop.RotationView{ID: "second", GearID: gearID, Position: "other_drive"}
	if _, err := s.legacyRotation(gearID, append(views, second)); !errors.Is(err, ErrWorkshopRotationPreview) {
		t.Fatalf("legacy read for ambiguous drive = %v", err)
	}
}

func TestWorkshopViewMountCertainty(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-24 * time.Hour)
	for _, tc := range []struct {
		name      string
		installed *time.Time
		want      workshop.Certainty
	}{
		{"already mounted", nil, workshop.CertaintyMinimum},
		{"dated installation", new(at.Add(-time.Hour)), workshop.CertaintyExact},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, owner := gearTestDB(t)
			ctx := t.Context()
			bike := insertGearForUsageTest(t, db, owner, "Road")
			var chain string
			if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type,type_key,slot_key,status,installed_at)
 VALUES($1,$2,'Chain','bike.chain','bike.chain','chain','active',$3) RETURNING id`, owner, bike, tc.installed).Scan(&chain); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `WITH g AS (
 INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains') RETURNING id)
 INSERT INTO chain_rotation_members(group_id,component_id,position,is_active) SELECT id,$3,1,true FROM g`, owner, bike, chain); err != nil {
				t.Fatal(err)
			}
			before, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
			if err != nil {
				t.Fatal(err)
			}
			commitWorkshopTest(t, db, owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: before.Revision, Changes: []WorkshopChange{
				{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
			}})
			insertActivityForUsageTest(t, db, owner, bike, 60000, 5400, 6000, 100, 100)
			view, err := db.WorkshopView(ctx, owner, WorkshopQuery{View: "part", Part: chain})
			if err != nil {
				t.Fatal(err)
			}
			if view.Part == nil || len(view.Rotations) != 1 || view.Rotations[0].ActivePartID != chain || len(view.Rotations[0].Rows) != 1 {
				t.Fatalf("missing mounted chain or rotation: %+v", view.Rotations)
			}
			unknown := tc.installed == nil
			member := view.Rotations[0].Rows[0]
			usage := member.InstallUsage[workshop.DistanceM]
			if member.StartUnknown != unknown || usage.HistoryGap != unknown || usage.Certainty != tc.want || usage.Minimum != 60000 || usage.Value != 60000 {
				t.Errorf("rotation: unknown start %v, usage %+v", member.StartUnknown, usage)
			}
			for name, totals := range map[string]WorkshopTotals{"mount": view.Part.SinceMount, "direct": view.Part.SinceDirect} {
				c := totals[workshop.DistanceM]
				if c.HistoryGap != unknown || c.Complete == unknown || c.Certainty != tc.want || c.Minimum != 60000 || c.Value != 60000 {
					t.Errorf("%s: %+v", name, c)
				}
			}
		})
	}
}

func TestWorkshopViewPositionDocumentedLater(t *testing.T) {
	at := workshopViewDay(1, 1)
	later := at.Add(time.Hour)
	for _, tc := range []struct {
		name, slot    string
		dated, joined bool
	}{
		{"undated", "", false, true},
		{"dated", "", true, true},
		{"real move", "other", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := at
			if tc.dated {
				first = at.Add(-time.Hour)
			}
			baseline := workshop.Change{ID: "import", At: first, Moves: []workshop.Move{
				{PartID: "p", GearID: "a", Slot: tc.slot},
				{PartID: "wheel", GearID: "a", Slot: "wheel_front"},
				{PartID: "r", ParentID: "wheel", Slot: tc.slot},
			}}
			s := workshopViewFixture(t, []workshop.Change{baseline, {At: later, Moves: []workshop.Move{
				{PartID: "p", GearID: "a", Slot: "chain"},
				{PartID: "r", ParentID: "wheel", Slot: "tire"},
			}}}, []workshop.Assignment{
				workshopViewUse("a", "early", at.Add(time.Minute), 40000, 0),
				workshopViewUse("a", "late", later, 20000, 0),
			})
			s.projection.Legacy = &workshop.Takeover{At: at, Baseline: []workshop.Change{baseline}}
			s.catalog = gear.NewAccountCatalog(gear.Schema)
			template := gear.Schema.WorkshopCatalog().Templates["bike"]
			s.projection.Definitions = map[workshop.Target]workshop.AssemblyDefinition{
				workshopGear("a"): {Target: workshopGear("a"), TypeKey: "bike", Template: &template, Options: map[string]string{"bike.drivetrain_type": "chain_derailleur"}},
				workshopPart("p"): {Target: workshopPart("p"), TypeKey: "bike.chain"},
			}
			s.projection.Rotations = []workshop.RotationGroup{{ID: "rotation", GearID: "a", Position: "chain", MemberIDs: []string{"p"},
				Interval: &workshop.RotationInterval{Metric: workshop.DistanceM, Limit: 50000}}}
			v := workshopViewRead(t, s, WorkshopQuery{Section: "intervals", Part: "r"})
			start, want := later, 20000.
			if tc.joined {
				start, want = first, 60000
				if len(v.Intervals) != 1 || !v.Intervals[0].PositionFrom.Equal(later) {
					t.Fatalf("tyre interval: %+v", v.Intervals)
				}
			}
			unknown := tc.joined && !tc.dated
			for _, id := range []string{"r", "p"} {
				v = workshopViewRead(t, s, WorkshopQuery{Part: id})
				counter := v.Part.SinceMount[workshop.DistanceM]
				if !v.Part.Today.Since.Equal(start) || counter.HistoryGap != unknown || counter.Complete == unknown || counter.Minimum != want {
					t.Errorf("part %s: %+v", id, counter)
				}
			}
			member := v.Rotations[0].Rows[0]
			c := member.InstallUsage[workshop.DistanceM]
			if member.StartUnknown != unknown || !member.Installation.Start.Equal(start) || c.Minimum != want ||
				c.MetricCertainty != v.Part.SinceMount[workshop.DistanceM].MetricCertainty || member.Progress.Due != tc.joined {
				t.Errorf("rotation: %+v, progress %+v", c, member.Progress)
			}
		})
	}
}
