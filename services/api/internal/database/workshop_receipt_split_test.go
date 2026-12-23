package database

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A cancelled share leaves its part of the receipt open. It can be recorded
// anew, the split can be dissolved with one or no share left, and a receipt
// without any share can be booked whole or split anew.
func TestWorkshopReceiptSplitAfterCancelledShare(t *testing.T) {
	x := newWorkshopSwapTest(t)
	bike := WorkshopRef{Kind: "gear", ID: x.bike}
	document, err := x.db.InsertGearDocument(t.Context(), &model.GearDocument{UserID: x.owner, GearID: &x.bike, DocType: "receipt",
		OriginalFilename: "bill.pdf", ContentType: "application/pdf", FileSizeBytes: 42})
	if err != nil {
		t.Fatal(err)
	}
	change := func(target WorkshopRef, supersedes, cost string) WorkshopChange {
		return WorkshopChange{Kind: "cost", At: x.day(3), Target: target, Supersedes: supersedes, Data: json.RawMessage(`{"cost":` + cost + `}`)}
	}
	receiptAs := ""
	receipt := func(split string) WorkshopChange {
		return change(WorkshopRef{Kind: "account"}, receiptAs, `{"receipt":{"id":"`+document.ID+`","amount":"60","currency":"EUR","split":`+split+`}}`)
	}
	share := func(amount, supersedes string) WorkshopChange {
		return change(bike, supersedes, `{"posting":{"kind":"purchase","state":"booked","amount":"`+amount+`","currency":"EUR","payerGearId":"`+x.bike+`","receiptIds":["`+document.ID+`"]}}`)
	}
	cancel := func(posting string) WorkshopChange {
		return change(bike, "", `{"decision":{"postingId":"`+posting+`","action":"reverse"}}`)
	}
	commit := func(changes ...WorkshopChange) []string {
		t.Helper()
		return x.commit(x.request(changes...).Changes...).OperationIDs
	}
	refused := func(name string, changes ...WorkshopChange) {
		t.Helper()
		if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, x.request(changes...)); !errors.Is(err, ErrWorkshopInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	accepted := func(name string, changes ...WorkshopChange) {
		t.Helper()
		if _, err := x.db.PreviewWorkshop(t.Context(), x.owner, x.request(changes...)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	ids := commit(receipt("true"), share("20", ""), share("40", ""))
	receiptAs = ids[0]
	small, large := ids[1], ids[2]
	refused("lowered share", share("30", large))
	refused("share beyond the receipt", share("1", ""))

	commit(cancel(small))
	refused("split below the receipt", receipt("true"), share("40", large), share("10", ""))
	refused("split with one share", receipt("true"), share("60", large))
	refused("more than the rest", share("21", ""))
	refused("lowered share after a cancellation", share("30", large))
	accepted("part of the rest", share("5", ""))
	accepted("rest filled in the split", receipt("true"), share("40", large), share("20", ""))
	accepted("dissolved with one share", receipt("false"), share("60", large))

	again := commit(share("20", ""))[0]
	refused("rest already filled", share("20", ""))
	refused("lowered share once it is filled", share("30", large))
	commit(cancel(again))
	commit(cancel(large))
	accepted("split anew", receipt("true"), share("25", ""), share("35", ""))
	accepted("dissolved without a share", receipt("false"))

	ids = commit(receipt("false"), share("60", ""))
	view, err := x.db.WorkshopView(t.Context(), x.owner, WorkshopQuery{View: "costs"})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Costs.Postings) != 1 || view.Costs.Postings[0].ID != ids[1] || view.Costs.Postings[0].Amount != "60" ||
		len(view.Costs.Receipts) != 1 || view.Costs.Receipts[0].Split || view.Costs.Receipts[0].Amount != "60" {
		t.Errorf("costs %+v", view.Costs)
	}
	s, err := loadWorkshopSnapshot(t.Context(), x.db.Pool, x.owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workshop.Replay(s.history); err != nil {
		t.Errorf("replay: %v", err)
	}
}
