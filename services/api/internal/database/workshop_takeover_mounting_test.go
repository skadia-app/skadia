package database

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A tyre taken over inside its wheel has no documented position before the
// takeover, but it was mounted all along. Its current mounting and its
// history interval start at the legacy installation, not at the takeover,
// and its running counters include the earlier rides. Filtered by its
// position, the history keeps the undocumented time out.
func TestWorkshopTakeoverDatesMountingInsideAssembly(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	part := func(name, typ string, parent any) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,parent_component_id,name,type,type_key,status,installed_at,attributes)
 VALUES($1,$2,$3,$4,$5,$5,'active',now()-interval '60 days','{}'::jsonb) RETURNING id`, f.owner, f.gear, parent, name, typ).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	wheel := part("Wheel 1", "bike.wheel", nil)
	tire := part("Tyre 1", "bike.tire", wheel)
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, f.gear); err != nil {
		t.Fatal(err)
	}
	installedAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := db.Pool.QueryRow(ctx, `SELECT installed_at FROM gear_components WHERE id=$1`, tire).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	installed := installedAt()
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	takenOver := f.takeoverState(t)
	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "inventory", Section: "items", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if view.TakenOverAt == nil {
		t.Fatalf("not taken over: %+v", takenOver)
	}
	at := *view.TakenOverAt
	tireRow := workshopRowFor(t, view, workshopPart(tire))
	if !installed.Before(at.Add(-24 * time.Hour)) {
		t.Fatalf("tyre installed %s, takeover %s", installed, at)
	}
	// The equipment records keep the installation date too.
	if got := installedAt(); !got.Equal(installed) {
		t.Fatalf("installation date %s after the takeover, was %s", got, installed)
	}
	if !tireRow.Today.Since.Equal(installed) || tireRow.Today.Position != "tire" {
		t.Fatalf("tyre today %+v, want since %s at tire", tireRow.Today, installed)
	}
	if tireRow.Group == nil || !tireRow.Group.Start.Equal(installed) || tireRow.Group.Position != "tire" {
		t.Fatalf("tyre group %+v", tireRow.Group)
	}
	if got := tireRow.SinceMount[workshop.DistanceM].Value; got != 12000 {
		t.Fatalf("tyre distance since mounting %v, want the ride before the takeover", got)
	}

	history, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "history", Section: "intervals", Part: tire, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Intervals) != 1 {
		t.Fatalf("intervals %+v", history.Intervals)
	}
	bar := history.Intervals[0]
	if !bar.Start.Equal(installed) || !bar.End.IsZero() || bar.Position != "tire" || !bar.PositionFrom.Equal(at) {
		t.Fatalf("interval %+v, want %s → open at tire from %s", bar, installed, at)
	}
	// The interval's evidence includes the ride before the takeover, also
	// when the client names the interval's position.
	for _, position := range []string{"", "tire"} {
		evidence, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "history", Section: "evidence", Part: tire, Position: position,
			Interval: bar.Start.Format(time.RFC3339Nano), Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(evidence.Evidence) != 1 || evidence.Evidence[0].ActivityID != f.activity {
			t.Fatalf("evidence at %q: %+v", position, evidence.Evidence)
		}
	}

	positioned, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "history", Section: "intervals", Part: tire, Position: "tire", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(positioned.Intervals) != 1 || !positioned.Intervals[0].Start.Equal(at) || !positioned.Intervals[0].PositionFrom.IsZero() {
		t.Fatalf("intervals at tire %+v", positioned.Intervals)
	}
}

// The older records place a cassette on its gear, where the layout has one
// position for it, and today inside the rear wheel. The takeover documents
// the wheel only from the takeover on, but the cassette was mounted all
// along: its mounting, its history, its installation date and a change
// preview all start at the installation.
func TestWorkshopTakeoverDatesMountingAtAnImpliedPosition(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	// A trail bike's layout has a single gear position for a cassette; a
	// chain rotation makes the takeover apply that layout.
	f.exec(t, `UPDATE gear SET type='bike.mtb.all_mountain_trail' WHERE id=$1`, f.gear)
	part := func(name, typ string, parent any) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,parent_component_id,name,type,type_key,status,installed_at,attributes)
 VALUES($1,$2,$3,$4,$5,$5,'active',now()-interval '60 days','{}'::jsonb) RETURNING id`, f.owner, f.gear, parent, name, typ).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	chainA, chainB := part("Chain A", "bike.chain", nil), part("Chain B", "bike.chain", nil)
	var group string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains') RETURNING id`, f.owner, f.gear).Scan(&group); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,last_swapped_at)
 VALUES($1,$2,1,false,now()-interval '30 days'),($1,$3,2,true,NULL)`, group, chainA, chainB)
	wheel := part("Wheel 1", "bike.wheel", nil)
	cassette := part("Cassette 1", "bike.cassette", wheel)
	tire := part("Tyre 1", "bike.tire", wheel)
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, f.gear); err != nil {
		t.Fatal(err)
	}
	var installed time.Time
	if err := db.Pool.QueryRow(ctx, `SELECT installed_at FROM gear_components WHERE id=$1`, cassette).Scan(&installed); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("result %+v", result)
	}
	history, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "history", Section: "intervals", Part: cassette, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if history.TakenOverAt == nil {
		t.Fatal("not taken over")
	}
	at := *history.TakenOverAt
	// The shape under test: a span at the implied gear position up to the
	// takeover, then one inside the wheel.
	snapshot, err := loadWorkshopSnapshot(ctx, db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	var spans []workshop.Span
	for _, span := range snapshot.projection.Timeline.Effective {
		if span.PartID == cassette {
			spans = append(spans, span)
		}
	}
	if len(spans) != 2 || spans[0].Position != "drivetrain" || !spans[0].Start.Equal(installed) || !spans[0].End.Equal(at) || !spans[1].Start.Equal(at) {
		t.Fatalf("effective spans %+v, want the implied position up to the takeover %s", spans, at)
	}
	if len(history.Intervals) != 1 {
		t.Fatalf("intervals %+v", history.Intervals)
	}
	if bar := history.Intervals[0]; !bar.Start.Equal(installed) || !bar.End.IsZero() || bar.Position != "cassette" || !bar.PositionFrom.Equal(at) {
		t.Fatalf("interval %+v, want %s → open at cassette from %s", bar, installed, at)
	}

	view, err := db.WorkshopView(ctx, f.owner, WorkshopQuery{View: "inventory", Section: "items", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	row := workshopRowFor(t, view, workshopPart(cassette))
	if !row.Today.Since.Equal(installed) || row.Group == nil || !row.Group.Start.Equal(installed) {
		t.Fatalf("cassette today %+v group %+v, want since %s", row.Today, row.Group, installed)
	}
	if got := row.SinceMount[workshop.DistanceM].Value; got != 12000 {
		t.Fatalf("cassette distance since mounting %v, want the ride before the takeover", got)
	}
	var stored time.Time
	if err := db.Pool.QueryRow(ctx, `SELECT installed_at FROM gear_components WHERE id=$1`, cassette).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored.Equal(installed) {
		t.Fatalf("installation date %s after the takeover, was %s", stored, installed)
	}

	// Removing the cassette ends the mounting that began at the
	// installation; the preview names that start.
	data, err := json.Marshal(workshop.Effects{Moves: []workshop.Move{{PartID: cassette}}})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := db.PreviewWorkshop(ctx, f.owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []WorkshopChange{
		{Kind: "move", At: time.Now().UTC(), Target: WorkshopRef{Kind: "part", ID: cassette}, Data: data},
	}})
	if err != nil {
		t.Fatal(err)
	}
	mounted := func(list []WorkshopMountUse) *WorkshopMountUse {
		i := slices.IndexFunc(list, func(m WorkshopMountUse) bool { return m.PartID == cassette })
		if i < 0 {
			return nil
		}
		return &list[i]
	}
	before, after := mounted(preview.MountImpact.Before.Effective), mounted(preview.MountImpact.After.Effective)
	if before == nil || !before.Start.Equal(installed) || !before.End.IsZero() || !before.PositionFrom.Equal(at) {
		t.Fatalf("preview before %+v, want %s → open", preview.MountImpact.Before, installed)
	}
	if after == nil || !after.Start.Equal(installed) || after.End.IsZero() || !after.PositionFrom.Equal(at) {
		t.Fatalf("preview after %+v, want %s → removal", preview.MountImpact.After, installed)
	}
	// Before the takeover the tyre sat on the gear at an unknown position;
	// since the takeover it has one in the wheel. Nothing is left to choose
	// for it. The wheel still waits for its position.
	unplaced := func(id string) bool {
		return slices.ContainsFunc(preview.Issues, func(i WorkshopIssue) bool { return i.Code == "chooseSlot" && i.Target == workshopPart(id) })
	}
	if unplaced(tire) || !unplaced(wheel) {
		t.Fatalf("position warnings %+v", preview.Issues)
	}
}

// The older records allow a tyre on the bike beside another one in its front
// wheel. Such an account converts: the tyre on the bike stays there without a
// position, and the review asks for it.
func TestWorkshopTakeoverOfTyresAtOnePosition(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	f := newTakeoverFixture(t, db)
	part := func(name, typ string, parent any, attributes string) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,parent_component_id,name,type,type_key,status,installed_at,attributes)
 VALUES($1,$2,$3,$4,$5,$5,'active',now()-interval '60 days',$6::jsonb) RETURNING id`, f.owner, f.gear, parent, name, typ, attributes).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// The rotation gives the bike a layout with positions.
	first, second := part("Chain 1", "bike.chain", nil, `{}`), part("Chain 2", "bike.chain", nil, `{}`)
	var group string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO chain_rotation_groups(user_id,gear_id,name) VALUES($1,$2,'Chains') RETURNING id`, f.owner, f.gear).Scan(&group); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO chain_rotation_members(group_id,component_id,position,is_active,last_swapped_at)
 VALUES($1,$2,1,false,now()-interval '30 days'),($1,$3,2,true,NULL)`, group, first, second)
	wheel := part("Front wheel", "bike.wheel", nil, `{"position.front_rear":"front"}`)
	inside := part("Tyre in the wheel", "bike.tire", wheel, `{}`)
	direct := part("Tyre on the bike", "bike.tire", nil, `{"position.front_rear":"front"}`)
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, f.gear); err != nil {
		t.Fatal(err)
	}
	if result := f.run(t, WorkshopTakeoverOptions{}); result.Outcome != WorkshopTakeoverActivated || !f.takenOver(t) {
		c, _ := f.check(t)
		t.Fatalf("result %+v, check %+v", result, c)
	}
	if s := f.place(t, direct); s.GearID != f.gear || s.Slot != "" || !s.End.IsZero() {
		t.Errorf("the tyre on the bike is at %+v", s)
	}
	if s := f.place(t, inside); s.ParentID != wheel || !s.End.IsZero() {
		t.Errorf("the tyre in the wheel is at %+v", s)
	}
	conflicts := f.snapshot(t).projection.Legacy.Conflicts
	if !slices.ContainsFunc(conflicts, func(c workshop.LegacyConflict) bool { return c.Target.ID == direct && c.Code == "slot_conflict" }) {
		t.Errorf("conflicts %+v", conflicts)
	}
}
