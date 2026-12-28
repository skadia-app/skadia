package database

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (x workshopMergeTest) confirm(r WorkshopRequest) WorkshopResult {
	x.t.Helper()
	p, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r)
	if err != nil || len(p.blocking()) > 0 {
		x.t.Fatalf("preview: %v %+v", err, p.Issues)
	}
	r.Digest = p.Digest
	result, err := x.db.CommitWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatal(err)
	}
	return result
}

func (x workshopMergeTest) rejected(change WorkshopChange) {
	x.t.Helper()
	rev := x.revision()
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: rev, Changes: []WorkshopChange{change}}
	if _, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r); !errors.Is(err, ErrWorkshopInvalid) && !errors.Is(err, ErrWorkshopTarget) {
		x.t.Fatalf("expected rejected %s, got %v", change.Kind, err)
	}
	if x.revision() != rev {
		x.t.Fatal("failed edit changed revision")
	}
}

func TestWorkshopMergedImportedMaintenance(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	x := workshopMergeTest{t, db, f.owner}
	ctx := t.Context()
	source, primary, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	f.exec(t, `INSERT INTO gear_components(id,user_id,name,type,status,gear_id,installed_at) VALUES
	($1,$4,'Old','bike.chain','stored',NULL,NULL),
	($2,$4,'Current','bike.chain','active',$5,NOW()-interval '2 days'),
	($3,$4,'Unrelated','bike.chain','stored',NULL,NULL)`, source, primary, other, f.owner, f.gear)
	var intervals []string
	for _, name := range []string{"Clean", "Inspect"} {
		task, err := db.CreateServiceInterval(ctx, source, &model.GearServiceIntervalCreate{Name: name, MetricKey: "distance_m", IntervalValue: 200000, IsRecurring: new(true)})
		if err != nil {
			t.Fatal(err)
		}
		intervals = append(intervals, task.ID)
	}
	log, err := db.CreateServiceEvent(ctx, source, &ServiceEventCreate{IntervalID: &intervals[0], PerformedAt: "2024-02-03", Description: new("Initial")})
	if err != nil {
		t.Fatal(err)
	}
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	x.confirm(x.merge(WorkshopRef{Kind: "part", ID: source}, primary, nil))
	target := WorkshopRef{Kind: "part", ID: primary}
	ledger := f.snapshot(t).projection.Services
	if len(ledger.Tasks) != 2 || len(ledger.Events) != 1 || f.place(t, primary).GearID != f.gear {
		t.Fatalf("merge: %+v", ledger)
	}
	at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range intervals {
		j := slices.IndexFunc(ledger.Tasks, func(task workshop.ServiceTask) bool { return task.ID == workshop.LegacyTaskID(id) })
		if j < 0 {
			t.Fatal("missing interval")
		}
		task := ledger.Tasks[j]
		if task.Target.ID != primary || task.UnknownStart != (i == 1) {
			t.Fatalf("imported start: %+v", task)
		}
		def := task.Definition()
		def.Start, def.UnknownStart, def.StartStated = at.AddDate(0, 0, i), false, true
		data, err := json.Marshal(workshop.Effects{Service: &workshop.ServiceChange{Task: &def, Legacy: task.Source()}})
		if err != nil {
			t.Fatal(err)
		}
		change := WorkshopChange{Kind: "service", At: at, Target: WorkshopRef{Kind: "part", ID: other}, Data: data}
		x.rejected(change)
		change.Target = target
		x.commit(change)
		x.rejected(change)
		ledger = f.snapshot(t).projection.Services
		if len(ledger.Events) != 1 || !slices.Equal(ledger.Events[0].TaskIDs, []string{workshop.LegacyTaskID(intervals[0])}) {
			t.Fatalf("detached service: %+v", ledger.Events)
		}
	}
	event := ledger.Events[0]
	if !event.Legacy || event.ID != log.ID || event.Target.ID != primary {
		t.Fatalf("service: %+v", event)
	}
	event.Description = "Corrected"
	data, err := json.Marshal(workshop.Effects{Service: &workshop.ServiceChange{Legacy: event.Source(), Event: &event.ServiceWork}})
	if err != nil {
		t.Fatal(err)
	}
	change := WorkshopChange{Kind: "service", At: event.At, Target: target, Data: data}
	result := x.commit(change)
	x.rejected(WorkshopChange{Kind: "cancel", At: at, Target: target, Supersedes: result.OperationIDs[0], Data: json.RawMessage(`{}`)})
	if err := db.DeleteServiceInterval(ctx, f.owner, intervals[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteServiceEvent(ctx, f.owner, log.ID); err != nil {
		t.Fatal(err)
	}
	ledger = f.snapshot(t).projection.Services
	if len(ledger.Events) != 0 || len(ledger.Tasks) != 1 || !ledger.Tasks[0].StartStated || !ledger.Tasks[0].Start.Equal(at) {
		t.Fatalf("reloaded: %+v", ledger)
	}
}

func TestWorkshopHistoryEntryNumber(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	ops := []workshop.Operation{
		{At: at.Add(-time.Nanosecond), Order: 1},
		{At: at, Order: -7}, {At: at, Order: 1}, {At: at, Order: 3},
		{At: at.Add(time.Nanosecond), Order: 1},
	}
	for i, want := range []int{0, 1, 2, 3, 0} {
		if got := historyEntryNumber(ops, i); got != want {
			t.Errorf("entry %d: got %d, want %d", i, got, want)
		}
	}
}

// A single page must know the effective target and values even when the
// operation that established the relationship is on another page.
func TestWorkshopMergedHistoryPage(t *testing.T) {
	db, owner := gearTestDB(t)
	x := workshopMergeTest{t, db, owner}
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	x.commit(WorkshopChange{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
	created := x.commit(
		WorkshopChange{Kind: "create", At: at, Target: WorkshopRef{Kind: "gear", LocalRef: "a"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"First"}}`)},
		WorkshopChange{Kind: "create", At: at, Order: 1, Target: WorkshopRef{Kind: "gear", LocalRef: "b"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.road","name":"Second"}}`)},
	)
	source := WorkshopRef{Kind: "gear", ID: created.References["a"].ID}
	target := WorkshopRef{Kind: "gear", ID: created.References["b"].ID}
	workAt := at.Add(time.Hour)
	activity := uuid.NewString()
	x.run(`INSERT INTO activities(id,user_id,sport_type,started_at,is_group_secondary) VALUES($1,$2,'cycling',$3,false)`, activity, owner, workAt)
	old := x.commit(WorkshopChange{Kind: "service", At: workAt, Target: source, Data: json.RawMessage(`{"service":{"event":{"description":"First record"}}}`)},
		WorkshopChange{Kind: "service", At: workAt, Order: 1, Target: target, Data: json.RawMessage(`{"service":{"event":{"description":"Second record"}}}`)},
		WorkshopChange{Kind: "opening", At: workAt, Order: 2, Target: source, Data: json.RawMessage(`{"balances":{"distance_m":50000},"anchor":{"activityId":"` + activity + `","boundary":"start"}}`)})
	key := "merge:" + source.ID + ":event:operation:" + old.OperationIDs[0] + ":operation:" + old.OperationIDs[1]
	x.confirm(x.merge(source, target.ID, map[string]string{key: "same"}))
	x.run(`UPDATE activities SET started_at=started_at-interval '2 min' WHERE id=$1`, activity)
	q := WorkshopQuery{View: "history", Gear: target.ID, Section: "operations", Limit: 1}
	var rows []workshop.Operation
	for {
		v, err := db.WorkshopView(ctx, owner, q)
		if err != nil || len(v.Operations) != 1 {
			t.Fatalf("history page: %v %+v", err, v.Operations)
		}
		if len(v.AnchorIssues) != 1 || v.AnchorIssues[0].Target.ID != target.ID || v.AnchorIssues[0].Parameters["operationId"] != old.OperationIDs[2] {
			t.Fatalf("missing warning on merged target: %+v", v.AnchorIssues)
		}
		if v.Operations[0].At.Equal(workAt) {
			rows = append(rows, v.Operations[0])
		}
		if v.NextCursor == "" {
			break
		}
		q.Cursor = v.NextCursor
	}
	if len(rows) != 3 || !rows[0].Final || rows[1].Final || rows[2].EditTarget == nil || *rows[2].EditTarget != created.References["b"] || rows[2].Target != created.References["a"] {
		t.Fatalf("editing rights: %+v", rows)
	}
	for i, op := range rows {
		if op.DisplayOrder != i+1 {
			t.Fatalf("single-entry page lost position %d: %+v", i+1, op)
		}
	}
	if !rows[0].EvidenceOnly || rows[1].EvidenceOnly || rows[0].Origin == nil || rows[0].Origin.Name != "First" ||
		rows[2].Origin == nil || rows[2].Origin.Name != "First" {
		t.Fatalf("missing source or ambiguous evidence: %+v", rows)
	}
	var effective, original workshop.Effects
	if json.Unmarshal(rows[1].EditData, &effective) != nil || json.Unmarshal(rows[1].Data, &original) != nil ||
		effective.Service.Event.Description != "Second record\nFirst record" || original.Service.Event.Description != "Second record" {
		t.Fatalf("recorded and combined values: %+v", rows[1])
	}
	change := WorkshopChange{Kind: "service", At: at, Target: target, Data: json.RawMessage(`{"service":{"event":{"description":"Single visit"}}}`), Supersedes: rows[0].ID}
	x.rejected(change)
	change.Supersedes = rows[1].ID
	forged := change
	forged.Data = json.RawMessage(`{"mergedEdit":true,"service":{"event":{"description":"Single visit"}}}`)
	x.rejected(forged)
	result := x.commit(change)
	x.rejected(change)
	change.Supersedes = result.OperationIDs[0]
	change.At = workAt
	result = x.commit(change)
	s, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	if events := s.projection.Services.Events; len(events) != 1 || events[0].Description != "Single visit" {
		t.Fatalf("repeated correction restored earlier text: %+v", events)
	}
	x.commit(WorkshopChange{Kind: "cancel", At: workAt, Target: target, Supersedes: result.OperationIDs[0], Data: json.RawMessage(`{}`)})
	s, err = loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.projection.Services.Events) != 0 {
		t.Fatal("service evidence became effective again")
	}
}

func (x workshopMergeTest) checkSharedExpense(part, service string, at time.Time) {
	x.t.Helper()
	target := WorkshopRef{Kind: "part", ID: part}
	query := WorkshopQuery{Part: part, View: "history", Section: "operations", Limit: 50}
	posting := func(amount, linked string) (string, *workshop.CostEntry) {
		x.t.Helper()
		view, err := x.db.WorkshopView(x.t.Context(), x.owner, query)
		if err != nil {
			x.t.Fatal(err)
		}
		var id string
		var entry *workshop.CostEntry
		for _, op := range view.Operations {
			if op.Final || op.Kind != "cost" || op.EditData == nil {
				continue
			}
			var e workshop.Effects
			if err := json.Unmarshal(op.EditData, &e); err != nil || e.MergedEdit {
				x.t.Fatalf("invalid editable payload: %v %+v", err, e)
			}
			if e.Cost.Posting != nil {
				if entry != nil {
					x.t.Fatal("both records editable")
				}
				id, entry = op.ID, e.Cost.Posting
			}
		}
		if entry == nil || entry.Amount != amount || entry.ServiceID != linked || len(entry.ReceiptIDs) != 2 {
			x.t.Fatalf("shared expense: %+v", entry)
		}
		return id, entry
	}
	correct := func(id string, entry *workshop.CostEntry, amount string) {
		entry.Amount = amount
		data, err := json.Marshal(workshop.Effects{Cost: &workshop.CostChange{Posting: entry}})
		if err != nil {
			x.t.Fatal(err)
		}
		x.commit(WorkshopChange{Kind: "cost", At: at, Target: target, Supersedes: id, Data: data})
	}
	root, entry := posting("40", service)
	correct(root, entry, "45")
	posting("45", service)
	decision := WorkshopChange{Kind: "cost", At: at, Order: 1, Target: target, Data: json.RawMessage(`{"cost":{"decision":{"postingId":"` + root + `","action":"keep"}}}`)}
	x.commit(WorkshopChange{Kind: "cancel", At: at, Target: target, Supersedes: service, Data: json.RawMessage(`{}`)}, decision)
	id, entry := posting("45", "")
	correct(id, entry, "47")
	posting("47", "")
	decision.Data = json.RawMessage(`{"cost":{"decision":{"postingId":"` + root + `","action":"reverse"}}}`)
	x.commit(decision)
	view, err := x.db.WorkshopView(x.t.Context(), x.owner, WorkshopQuery{Part: part, View: "costs"})
	if err != nil || view.Costs == nil || len(view.Costs.Totals) != 0 {
		x.t.Fatalf("reversal: %+v %v", view.Costs, err)
	}
}

func TestWorkshopMergedSeriesMetadataOnSingleReadingPage(t *testing.T) {
	series := func(id, name string) workshop.Operation {
		return workshop.Operation{Kind: "service", ID: id, Version: 1, At: time.Unix(1, 0), Target: workshopPart(id),
			Data: json.RawMessage(`{"service":{"series":{"name":"` + name + `","key":"length","unit":"mm","direction":"increasing"}}}`)}
	}
	point := workshop.Operation{Kind: "service", ID: "reading", Version: 1, Target: workshopPart("a"),
		Data:     json.RawMessage(`{"service":{"point":{"seriesId":"left","value":7}}}`),
		EditData: json.RawMessage(`{"service":{"point":{"seriesId":"right","value":7}}}`)}
	x := workshopSelection{workshopSnapshot: &workshopSnapshot{history: []workshop.Operation{series("left", "Original"), series("right", "Current"), point}},
		v: &WorkshopView{Operations: []workshop.Operation{point}}}
	if err := x.readings(); err != nil {
		t.Fatal(err)
	}
	defs := x.v.MeasurementSeries
	if defs["left"].Name != "Original" || defs["right"].Name != "Current" || defs["right"].Unit != "mm" {
		t.Fatalf("definitions on reading page: %+v", defs)
	}
}
