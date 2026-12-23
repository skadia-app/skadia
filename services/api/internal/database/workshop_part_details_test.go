package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func commitWorkshopTest(t *testing.T, db *DB, owner string, r WorkshopRequest) WorkshopResult {
	t.Helper()
	preview, err := db.PreviewWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatalf("%v %+v", err, preview.Issues)
	}
	return result
}

func workshopRowFor(t *testing.T, v WorkshopView, target workshop.Target) WorkshopRow {
	t.Helper()
	for _, row := range v.Items {
		if row.Target == target {
			return row
		}
	}
	t.Fatalf("no row for %+v in %d items", target, len(v.Items))
	return WorkshopRow{}
}

// Parts whose type ages with time date their age from the purchase date,
// else the first mount; other types show none. A stored chain lists its
// latest elongation reading in the inventory. A
// fill shows its initial and last refill amounts, and renewing it keeps the
// old fill's history while the new fill starts with its own amount.
func TestWorkshopPartAgeReadingsAndFillRenewal(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Date(2026, 3, 14, 23, 30, 0, 0, time.UTC)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, target, ref, data string) {
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, At: at, Order: int64(len(r.Changes)), Target: WorkshopRef{Kind: target, LocalRef: ref}, Data: json.RawMessage(data)})
	}
	add("takeover", "account", "", `{"zone":"Europe/Berlin"}`)
	add("create", "gear", "bike", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road","purchasedAt":"2024-04-01","attributes":{"model_year":2024}}}`)
	add("create", "gear", "helmet", `{"identity":{"typeKey":"helmet","name":"Helmet","purchasedAt":"2023-06-01"}}`)
	add("create", "part", "wheel", `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`)
	add("create", "part", "tire", `{"identity":{"typeKey":"bike.tire","name":"Tire","purchasedAt":"2025-05-01","links":[{"url":"https://shop.example/tire","label":"Shop"}]}}`)
	add("create", "part", "fill", `{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`)
	add("create", "part", "chain", `{"identity":{"typeKey":"bike.chain","name":"Spare chain"}}`)
	add("move", "part", "wheel", `{"moves":[{"partId":"wheel","gearId":"bike","slot":"wheel_front"},{"partId":"tire","parentId":"wheel","slot":"tire"},{"partId":"fill","parentId":"wheel","slot":"sealant"}],"actions":[{"partId":"fill","parentId":"wheel","kind":"initialFill","volume":80,"unit":"ml","confirmedClosed":true}]}`)
	add("work", "part", "fill", `{"actions":[{"partId":"fill","parentId":"wheel","kind":"refill","volume":25,"unit":"ml"}]}`)
	add("service", "part", "chain", `{"service":{"series":{"name":"Elongation","key":"chain_elongation","unit":"%","direction":"increasing","limit":0.5}}}`)
	r.Changes[len(r.Changes)-1].Ref = "elongation"
	add("service", "part", "chain", `{"service":{"point":{"seriesId":"elongation","value":0.3}}}`)
	result := commitWorkshopTest(t, db, owner, r)
	ref := func(name string) workshop.Target { return result.References[name] }

	v, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: workshop.PartTarget, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	// The tyre's purchase date wins over its mount; the sealant's first
	// mount is a local date in the account zone (after midnight in Berlin).
	// Wheels and chains do not age with time.
	tire := workshopRowFor(t, v, ref("tire"))
	if a := tire.Age; a == nil || a.Basis != WorkshopAgePurchase || a.Since != "2025-05-01" {
		t.Fatalf("tire age %+v", a)
	}
	if len(tire.Links) != 1 || tire.Links[0] != (workshop.Link{URL: "https://shop.example/tire", Label: "Shop"}) {
		t.Fatalf("tire links %+v", tire.Links)
	}
	if a := workshopRowFor(t, v, ref("fill")).Age; a == nil || a.Basis != WorkshopAgeFirstMount || a.Since != "2026-03-15" {
		t.Fatalf("fill age %+v", a)
	}
	if a := workshopRowFor(t, v, ref("wheel")).Age; a != nil {
		t.Fatalf("wheel age %+v", a)
	}
	chain := workshopRowFor(t, v, ref("chain"))
	if chain.Age != nil {
		t.Fatalf("chain age %+v", chain.Age)
	}
	// Equipment: a helmet ages from its purchase, a bike does not.
	gearView, err := db.WorkshopView(ctx, owner, WorkshopQuery{Kind: workshop.GearTarget, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if a := workshopRowFor(t, gearView, ref("helmet")).Age; a == nil || a.Basis != WorkshopAgePurchase || a.Since != "2023-06-01" {
		t.Fatalf("helmet age %+v", a)
	}
	if a := workshopRowFor(t, gearView, ref("bike")).Age; a != nil {
		t.Fatalf("bike age %+v", a)
	}
	if chain.Care == nil || len(chain.Care.Measurements) != 1 || chain.Care.Measurements[0].Key != "chain_elongation" ||
		chain.Care.Measurements[0].Latest == nil || chain.Care.Measurements[0].Latest.Value != 0.3 {
		t.Fatalf("chain reading %+v", chain.Care)
	}
	fill := workshopRowFor(t, v, ref("fill")).Fill
	if fill == nil || fill.InitialML == nil || *fill.InitialML != 80 || fill.RefilledML != 25 || fill.LastRefill == nil ||
		fill.LastRefill.VolumeML != 25 || fill.LastRefill.Volume != 25 || fill.LastRefill.Unit != "ml" ||
		fill.Since != "2026-03-15" || fill.RefillCount != 1 {
		t.Fatalf("fill %+v", fill)
	}

	// Renew: the old fill is consumed with its history, the new one starts
	// with its own initial amount and no refills.
	wheel, old := ref("wheel").ID, ref("fill").ID
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision}
	renewAt := at.Add(48 * time.Hour)
	r.Changes = []WorkshopChange{
		{Kind: "create", At: renewAt, Target: WorkshopRef{Kind: "part", LocalRef: "new"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`)},
		{Kind: "move", At: renewAt, Order: 1, Target: WorkshopRef{Kind: "part", ID: old}, Data: json.RawMessage(`{"moves":[{"partId":"` + old + `"},{"partId":"new","parentId":"` + wheel + `","slot":"sealant"}],"actions":[{"partId":"` + old + `","parentId":"` + wheel + `","kind":"renewFill","replacementPartId":"new"},{"partId":"new","parentId":"` + wheel + `","kind":"initialFill","volume":60,"unit":"ml","confirmedClosed":true}]}`)},
	}
	result = commitWorkshopTest(t, db, owner, r)
	renewed := result.References["new"]
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Kind: workshop.PartTarget, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	before := workshopRowFor(t, v, workshopPart(old))
	if before.Today.State != workshop.StatusConsumed || before.Fill == nil || *before.Fill.InitialML != 80 || before.Fill.RefilledML != 25 ||
		before.Fill.RefillCount != 1 {
		t.Fatalf("old fill %+v %+v", before.Today, before.Fill)
	}
	after := workshopRowFor(t, v, renewed)
	if after.Fill == nil || after.Fill.InitialML == nil || *after.Fill.InitialML != 60 || after.Fill.RefilledML != 0 || after.Fill.LastRefill != nil ||
		after.Fill.Since != "2026-03-17" || after.Fill.RefillCount != 0 || after.Today.ParentID != wheel {
		t.Fatalf("new fill %+v %+v", after.Today, after.Fill)
	}
	// Before the renewal only the old fill has amounts.
	v, err = db.WorkshopView(ctx, owner, WorkshopQuery{Kind: workshop.PartTarget, Limit: 50, AsOf: at.Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if early := workshopRowFor(t, v, workshopPart(old)).Fill; early == nil || *early.InitialML != 80 || early.RefilledML != 25 ||
		early.RefillCount != 1 {
		t.Fatalf("earlier fill %+v", early)
	}
	if later := workshopRowFor(t, v, renewed).Fill; later != nil {
		t.Fatalf("fill before it started %+v", later)
	}
	// The consumed fill takes no refill.
	refill := WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "work", At: renewAt.Add(time.Hour), Target: WorkshopRef{Kind: "part", ID: old}, Data: json.RawMessage(`{"actions":[{"partId":"` + old + `","parentId":"` + wheel + `","kind":"refill","volume":20,"unit":"ml"}]}`)},
	}}
	preview, err := db.PreviewWorkshop(ctx, owner, refill)
	if err != nil {
		t.Fatal(err)
	}
	blocked := false
	for _, issue := range preview.Issues {
		blocked = blocked || issue.Severity == "blocking" && issue.Code == "inactiveFill"
	}
	if !blocked {
		t.Fatalf("refilled a consumed fill: %+v", preview.Issues)
	}
}
