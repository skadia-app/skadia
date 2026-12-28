package auth

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Keep the source account alive so the restore must allocate fresh IDs for
// both parts and their imported evidence. Journal IDs survive the transfer.
func TestWorkshopExportMergedCorrections(t *testing.T) {
	pool := openGearExportDB(t)
	ctx := t.Context()
	a := newAccount(t, pool)
	source, primary := uuid.NewString(), uuid.NewString()
	a.exec(`INSERT INTO gear_components(id,user_id,name,type,status) VALUES
		($1,$3,'Spare','bike.chain','stored'),($2,$3,'Chain','bike.chain','stored')`, source, primary, a.owner)
	task, err := a.db().CreateServiceInterval(ctx, source, &model.GearServiceIntervalCreate{Name: "Check", MetricKey: "distance_m", IntervalValue: 300000, IsRecurring: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	a.switchToHistory()
	part := func(id string) database.WorkshopRef { return database.WorkshopRef{Kind: "part", ID: id} }
	at := time.Now().UTC().Truncate(time.Microsecond)
	openings := a.commit(
		database.WorkshopChange{Kind: "opening", At: at, Target: part(source), Data: json.RawMessage(`{"balances":{"distance_m":300000}}`)},
		database.WorkshopChange{Kind: "opening", At: at, Order: 1, Target: part(primary), Data: json.RawMessage(`{"balances":{"distance_m":320000}}`)},
	)
	choose := func(change database.WorkshopChange, code, choice string) {
		t.Helper()
		view, err := a.db().WorkshopView(ctx, a.owner, database.WorkshopQuery{})
		if err != nil {
			t.Fatal(err)
		}
		req := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{change}}
		p, err := a.db().PreviewWorkshop(ctx, a.owner, req)
		if err != nil || len(p.Issues) != 1 || p.Issues[0].Code != code {
			t.Fatalf("%s: %v %+v", code, err, p.Issues)
		}
		issue := p.Issues[0]
		if choice == "" {
			for _, id := range issue.Choices {
				if id != "none" {
					choice = id
				}
			}
		}
		req.Decisions = map[string]string{issue.Key: choice}
		p, err = a.db().PreviewWorkshop(ctx, a.owner, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Digest = p.Digest
		if _, err := a.db().CommitWorkshop(ctx, a.owner, req); err != nil {
			t.Fatalf("commit %s: %v %+v", code, err, p.Issues)
		}
	}
	choose(database.WorkshopChange{Kind: "merge", At: at, Target: part(source), Data: json.RawMessage(fmt.Sprintf(`{"primaryId":%q}`, primary))}, "mergeOpening", "primary")
	choose(database.WorkshopChange{Kind: "cancel", At: at, Target: part(primary), Supersedes: openings.OperationIDs[1], Data: json.RawMessage(`{}`)}, "openingReplacement", "")
	if changed, err := a.db().UpdateServiceInterval(ctx, a.owner, task.ID, &model.GearServiceIntervalUpdate{Name: new("Inspect")}); err != nil || changed == nil {
		t.Fatalf("first correction: %v", err)
	}
	b := newAccount(t, pool)
	b.restore(exportEquipment(a))
	var current string
	if err := pool.QueryRow(ctx, `SELECT id FROM gear_components WHERE user_id=$1 AND name='Chain'`, b.owner).Scan(&current); err != nil || current == primary {
		t.Fatalf("restored part: %s %v", current, err)
	}
	tasks, err := b.db().ListServiceIntervals(ctx, b.owner, current)
	if err != nil || len(tasks) != 1 || tasks[0].Name != "Inspect" || tasks[0].ID == task.ID {
		t.Fatalf("restored intervals: %+v %v", tasks, err)
	}
	if changed, err := b.db().UpdateServiceInterval(ctx, b.owner, tasks[0].ID, &model.GearServiceIntervalUpdate{Name: new("Inspect again")}); err != nil || changed == nil || changed.Name != "Inspect again" {
		t.Fatalf("second correction: %+v %v", changed, err)
	}
	check := func(want float64) {
		t.Helper()
		v, err := b.db().WorkshopView(ctx, b.owner, database.WorkshopQuery{View: "part", Part: current})
		if err != nil || v.Part == nil || v.Part.Lifetime[workshop.DistanceM].Value != want {
			t.Fatalf("restored opening: %+v %v", v.Part, err)
		}
	}
	check(300000)
	b.commit(database.WorkshopChange{Kind: "opening", At: at, Target: part(current), Supersedes: openings.OperationIDs[0], Data: json.RawMessage(`{"balances":{"distance_m":310000}}`)})
	check(310000)
}

func TestWorkshopMergedGearPurchaseSurvivesRestore(t *testing.T) {
	pool := openGearExportDB(t)
	ctx := t.Context()
	a := newAccount(t, pool)
	source, primary := uuid.NewString(), uuid.NewString()
	a.exec(`INSERT INTO gear(id,user_id,name,type,scope,purchase_price,currency,purchase_date) VALUES
		($1,$3,'Former','bike','bike',40,'EUR','2025-01-01'),($2,$3,'Current','bike','bike',NULL,NULL,NULL)`, source, primary, a.owner)
	a.switchToHistory()
	gear := func(id string) database.WorkshopRef { return database.WorkshopRef{Kind: "gear", ID: id} }
	at := time.Now().UTC().Truncate(time.Microsecond)
	a.commit(database.WorkshopChange{Kind: "merge", At: at, Target: gear(source), Data: json.RawMessage(fmt.Sprintf(`{"primaryId":%q}`, primary))})
	change := func(target, payer, origin string) database.WorkshopChange {
		return database.WorkshopChange{Kind: "cost", At: at, Target: gear(target), Data: json.RawMessage(fmt.Sprintf(
			`{"cost":{"posting":{"kind":"purchase","state":"booked","amount":"45","currency":"EUR","payerGearId":%q,"legacy":{"kind":"gear","id":%q}}}}`, payer, origin))}
	}
	view, err := a.db().WorkshopView(ctx, a.owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []database.WorkshopChange{change(source, primary, source), change(primary, source, source), change(primary, primary, uuid.NewString())} {
		req := database.WorkshopRequest{Revision: view.Revision, RequestID: uuid.NewString(), Changes: []database.WorkshopChange{bad}}
		if _, err := a.db().PreviewWorkshop(ctx, a.owner, req); err == nil {
			t.Fatalf("accepted unrelated source, target or payer: %+v", bad)
		}
	}
	a.commit(change(primary, primary, source))
	b := newAccount(t, pool)
	b.restore(exportEquipment(a))
	restored := func(name string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `SELECT id FROM gear WHERE user_id=$1 AND name=$2`, b.owner, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	current, former := restored("Current"), restored("Former")
	if current == primary || former == source {
		t.Fatal("restore reused original gear IDs")
	}
	posting := workshop.LegacyReference{Kind: workshop.GearTarget, ID: former}.JournalID()
	costs := func() *database.WorkshopCostView {
		t.Helper()
		v, err := b.db().WorkshopView(ctx, b.owner, database.WorkshopQuery{View: "costs", Gear: current})
		if err != nil || v.Costs == nil {
			t.Fatalf("costs: %v", err)
		}
		return v.Costs
	}
	if v := costs(); len(v.Totals) != 1 || v.Totals[0].Amount != "45" || v.Operations[posting] == "" {
		t.Fatalf("restored purchase: %+v", v)
	}
	b.commit(database.WorkshopChange{Kind: "cost", At: at, Target: gear(current), Data: json.RawMessage(fmt.Sprintf(`{"cost":{"decision":{"postingId":%q,"action":"reverse"}}}`, posting))})
	if v := costs(); len(v.Totals) != 0 {
		t.Fatalf("reversed purchase: %+v", v)
	}
}
