package database

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// An account-wide alert list reads the notices section directly: every
// notice carries its id, kind, target and gear, the page reports the full
// count, and the rows keep the board's ranking across pages.
func TestWorkshopViewNoticesForAlertList(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	commit := func(r WorkshopRequest) WorkshopResult {
		t.Helper()
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return result
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind string, target WorkshopRef, ref, data string, when time.Time) {
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, Ref: ref, At: when, Order: int64(len(r.Changes)), Target: target, Data: json.RawMessage(data)})
	}
	add("takeover", WorkshopRef{Kind: "account"}, "", `{"zone":"UTC"}`, at)
	add("create", WorkshopRef{Kind: "gear", LocalRef: "bike"}, "", `{"identity":{"typeKey":"bike.road","name":"Road"}}`, at)
	add("create", WorkshopRef{Kind: "gear", LocalRef: "spare"}, "", `{"identity":{"typeKey":"bike.road","name":"Spare"}}`, at)
	add("create", WorkshopRef{Kind: "part", LocalRef: "wheel"}, "", `{"identity":{"typeKey":"bike.wheel","name":"Wheel"}}`, at)
	add("move", WorkshopRef{Kind: "part", LocalRef: "wheel"}, "", `{"moves":[{"partId":"wheel","gearId":"bike","slot":"wheel_front"}]}`, at)
	result := commit(r)
	bike := WorkshopRef{Kind: "gear", ID: result.References["bike"].ID}
	spare := WorkshopRef{Kind: "gear", ID: result.References["spare"].ID}
	wheel := WorkshopRef{Kind: "part", ID: result.References["wheel"].ID}

	series := `{"service":{"series":{"name":"%s","key":"wear","unit":"mm","direction":"increasing","limit":2}}}`
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision}
	add("service", wheel, "rim", fmt.Sprintf(series, "Rim wear"), at)
	add("service", wheel, "", `{"service":{"point":{"seriesId":"rim","value":2}}}`, at.Add(time.Hour))
	add("service", bike, "frame", fmt.Sprintf(series, "Frame wear"), at)
	add("service", bike, "", `{"service":{"point":{"seriesId":"frame","value":3}}}`, at.Add(2*time.Hour))
	add("service", spare, "chain", fmt.Sprintf(series, "Chain wear"), at)
	add("service", spare, "", `{"service":{"point":{"seriesId":"chain","value":1}}}`, at.Add(time.Hour))
	result = commit(r)
	frame, rim := result.OperationIDs[2], result.OperationIDs[0]

	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Section: "notices", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	// The newest reading ranks first; the reading below its limit is no notice.
	if v.Counts.Notices != 2 || v.Notices.Matches != 2 || len(v.Notices.Rows) != 1 || v.Notices.Counts.Open != 2 || v.Notices.Counts.Parts != 1 || v.NextCursor == "" || len(v.Items) != 0 {
		t.Fatalf("first page: %+v %+v", v.Counts, v.Notices)
	}
	first := v.Notices.Rows[0]
	if first.ID != frame || first.Kind != workshop.MeasurementNotice || first.Target != workshopGear(bike.ID) || first.GearID != bike.ID ||
		first.Name != "Frame wear" || first.TargetName != "Road" || first.GearName != "Road" || first.State != workshop.WearLimit || first.Measurement == nil || first.Measurement.Latest.Value != 3 {
		t.Fatalf("gear notice: %+v", first)
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Section: "notices", Limit: 1, Cursor: v.NextCursor})
	if err != nil || len(v.Notices.Rows) != 1 || v.NextCursor != "" || v.Notices.Matches != 2 {
		t.Fatalf("second page: %+v %v", v.Notices, err)
	}
	second := v.Notices.Rows[0]
	if second.ID != rim || second.Kind != workshop.MeasurementNotice || second.Target != workshopPart(wheel.ID) || second.GearID != bike.ID ||
		second.Name != "Rim wear" || second.Key != "wear" || second.TargetName != "Wheel" || second.Position != "wheel_front" || second.GearName != "Road" {
		t.Fatalf("part notice: %+v", second)
	}
	data, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "kind", "target", "gearId", "gearName", "name", "key", "targetName", "position", "state", "measurement"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("notice without %q: %s", key, data)
		}
	}
	// One gear selects its own notices and those of its mounted parts.
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: bike.ID, Section: "notices"})
	if err != nil || v.Notices.Matches != 2 || len(v.Notices.Rows) != 2 || v.Notices.Rows[0].ID != frame || v.Notices.Rows[1].ID != rim {
		t.Fatalf("equipment: %+v %v", v.Notices, err)
	}
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: spare.ID, Section: "notices"})
	if err != nil || v.Notices.Matches != 0 || len(v.Notices.Rows) != 0 {
		t.Fatalf("spare: %+v %v", v.Notices, err)
	}
}

// A fixed date counts no usage: its reminder carries the local date of the
// task, also east of UTC where the day begins on the date before.
func TestMaintenanceAlertNamesDeadline(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	const zone = "Pacific/Auckland"
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().In(loc).AddDate(0, 0, -3).Format(time.DateOnly)
	at := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, -10)
	account, bike := WorkshopRef{Kind: "account"}, WorkshopRef{Kind: "gear", LocalRef: "bike"}
	result := commitWorkshopTest(t, db, owner, WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: account, Data: json.RawMessage(`{"zone":"` + zone + `"}`)},
		{Kind: "create", At: at, Order: 1, Target: bike, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Road"}}`)},
		{Kind: "service", At: at, Order: 2, Target: bike, Data: json.RawMessage(`{"service":{"task":{"name":"Yearly service","zone":"` + zone + `","start":"` + at.Format(time.RFC3339) + `","oneOff":true,"date":"` + due + `"}}}`)},
	}})
	alerts, err := db.GetMaintenanceAlerts(ctx, owner, "")
	if err != nil || len(alerts) != 1 {
		t.Fatalf("alerts: %+v %v", alerts, err)
	}
	a := alerts[0]
	if a.IntervalType != "deadline" || a.DueOn != due || a.Unit != "" || !a.IsOverdue || a.ComponentID != "" || a.GearID != result.References["bike"].ID || a.GearName != "Road" {
		t.Fatalf("deadline: %+v", a)
	}
}

// Before the takeover the workshop has no service history of its own, so
// its notices stay empty and the original alert reader remains the source.
// Clients choose the reader by the view's activated flag.
func TestWorkshopViewNoticesBeforeTakeover(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Ski")
	component := insertComponentForUsageTest(t, db, gear, "Edge")
	setComponentUsageForUsageTest(t, db, component, 51000)
	insertServiceIntervalForUsageTest(t, db, component, "elevation_loss_m", 50000)
	alerts, err := db.GetMaintenanceAlerts(ctx, owner, "")
	if err != nil || len(alerts) != 1 {
		t.Fatalf("original alerts: %+v %v", alerts, err)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Section: "notices"})
	if err != nil || v.Activated || v.Notices.Matches != 0 || len(v.Notices.Rows) != 0 {
		t.Fatalf("notices before takeover: activated=%v %+v %v", v.Activated, v.Notices, err)
	}
}

// Reminders shown before the takeover remain visible although the interval's
// start is unknown, until recorded work answers the question.
func TestWorkshopKeepsRemindersThroughTakeover(t *testing.T) {
	db := mapLayerTestDB(t)
	ctx := t.Context()
	owner := insertTestUser(t, db)
	gear := insertGearForUsageTest(t, db, owner, "Ski")
	component := insertComponentForUsageTest(t, db, gear, "Edge")
	setComponentUsageForUsageTest(t, db, component, 51000)
	insertServiceIntervalForUsageTest(t, db, component, "elevation_loss_m", 50000)
	// The records name the equipment of this part but no installation date.
	unproven := insertComponentForUsageTest(t, db, gear, "Binding")
	setComponentUsageForUsageTest(t, db, unproven, 47000)
	insertServiceIntervalForUsageTest(t, db, unproven, "elevation_loss_m", 50000)
	if _, err := db.Pool.Exec(ctx, `UPDATE gear_components SET installed_at=NULL WHERE id=$1`, unproven); err != nil {
		t.Fatal(err)
	}
	commit := func(r WorkshopRequest) WorkshopResult {
		t.Helper()
		preview, err := db.PreviewWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatal(err)
		}
		r.Digest = preview.Digest
		result, err := db.CommitWorkshop(ctx, owner, r)
		if err != nil {
			t.Fatalf("%v %+v", err, preview.Issues)
		}
		return result
	}
	at := time.Now().UTC().Add(-time.Second)
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	result := commit(WorkshopRequest{RequestID: uuid.NewString(), Revision: v.Revision, Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
	}})
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Gear: gear, Section: "notices", Maintenance: "open"})
	if err != nil || len(v.Notices.Rows) != 2 || v.Notices.Counts.Open != 2 || v.Notices.Counts.Stored != 0 || v.Notices.Counts.Due != 0 {
		t.Fatalf("notices: %+v %v", v.Notices, err)
	}
	n := v.Notices.Rows[0]
	if n.State != workshop.Unclear || n.Task.Reported != workshop.Overdue || n.Task.Conditions[0].Reported.Value != 51000 {
		t.Fatalf("notice: %+v %+v", n, n.Task)
	}
	if n = v.Notices.Rows[1]; n.Target.ID != unproven || n.GearID != gear || n.GearName != "Ski" || n.Task.Reported != workshop.DueSoon {
		t.Fatalf("unproven mount: %+v %+v", n, n.Task)
	}
	alerts, err := db.GetMaintenanceAlerts(ctx, owner, "")
	if err != nil || len(alerts) != 2 || !alerts[0].Unconfirmed || alerts[0].IsOverdue || alerts[0].CurrentValue != 51000 {
		t.Fatalf("alerts: %+v %v", alerts, err)
	}
	page, err := GetGearMaintenance(ctx, db.Pool, owner, GearMaintenanceFilter{}, 10, 0, 0)
	if err != nil || page.Unknown != 2 || page.Overdue != 0 || page.Components[0].Intervals[0]["reported_status"] != "overdue" {
		t.Fatalf("maintenance: %+v %v", page, err)
	}
	commit(WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "service", At: time.Now().UTC(), Target: WorkshopRef{Kind: "part", ID: component}, Data: json.RawMessage(`{"service":{"event":{"taskIds":["` + v.Notices.Rows[0].ID + `"]}}}`)},
	}})
	if alerts, err = db.GetMaintenanceAlerts(ctx, owner, ""); err != nil || len(alerts) != 1 || alerts[0].ComponentID != unproven {
		t.Fatalf("after work: %+v %v", alerts, err)
	}
}

// Care done before a part was recorded counts from the day it was done.
func TestWorkshopTaskCanStartBeforeItsPart(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	last := at.AddDate(0, 0, -40)
	task := fmt.Sprintf(`{"service":{"task":{"key":"inspect","name":"Inspect","zone":"UTC","start":%q,"conditions":[{"metric":"elapsed_days","limit":30}]}}}`, last.Format(time.RFC3339))
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		{Kind: "service", At: last, Order: 2, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(task)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err = db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Section: "notices"})
	if err != nil || len(v.Notices.Rows) != 1 || v.Notices.Rows[0].State != workshop.Overdue || !v.Notices.Rows[0].Stored {
		t.Fatalf("notices: %+v %v", v.Notices, err)
	}
}
