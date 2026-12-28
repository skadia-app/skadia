package workshop

import (
	"slices"
	"testing"
)

func carePosting(service, amount string, docs ...string) CostChange {
	return CostChange{Posting: &CostEntry{Kind: CostService, State: CostBooked, Amount: amount, Currency: "EUR", Storage: true, ServiceID: service, ReceiptIDs: docs}}
}

func careDecision(t *testing.T, seq int64, target Target, posting string, action CostCancellation) Operation {
	t.Helper()
	op := costOp(t, seq, string(action)+"-"+posting, target, CostChange{Decision: &CostDecision{PostingID: posting, Action: action}}, "")
	op.RequestID = op.ID
	return markedCareEdit(t, op)
}

func TestMergedServiceCostsRetainEvidenceAcrossCorrectionsAndCancellation(t *testing.T) {
	for _, kind := range []string{PartTarget, GearTarget} {
		for _, both := range []bool{false, true} {
			name := kind + " source only"
			if both {
				name = kind + " both"
			}
			t.Run(name, func(t *testing.T) {
				a, b, c := Target{kind, "a"}, Target{kind, "b"}, Target{kind, "c"}
				work := ServiceChange{Event: &ServiceWork{Description: "Check"}}
				h := append(careHistory(t, a, b, c),
					serviceOp(t, 4, "first", a, 1, work, ""),
					serviceOp(t, 5, "second", b, 2, work, ""),
					costOp(t, 6, "fee-a", a, carePosting("first", "30", "proof-a"), ""),
					costOp(t, 7, "revision-a", a, carePosting("first", "40", "another"), "fee-a"))
				id, version := "fee-a", "revision-a"
				docs := []string{"another", "proof-a"}
				if both {
					h = append(h, costOp(t, 8, "fee-b", b, carePosting("second", "40", "proof-b"), ""))
					id, version = "fee-b", "fee-b"
					docs = append(docs, "proof-b")
				}
				h = append(h, careMerge(t, 9, a, b, carePair("first", "second", "same")))
				before := careProjection(t, h)
				if before.Costs.Operations[id] != version || before.Costs.active[id].ServiceID != "second" {
					t.Fatal(before.Costs)
				}
				if both {
					for _, bad := range []Operation{careDecision(t, 10, b, "fee-a", ReverseCost), costOp(t, 10, "bad", b, carePosting("second", "45"), "revision-a")} {
						if _, err := Replay(append(h, bad)); err == nil {
							t.Fatalf("acted on mere evidence: %s", bad.ID)
						}
					}
				}
				for _, bad := range []Operation{
					costOp(t, 10, "lost", b, carePosting("", "45"), version),
					costOp(t, 10, "wrong", b, carePosting("first", "45"), version),
					costOp(t, 10, "other", c, carePosting("second", "45"), version),
					careDecision(t, 10, b, id, KeepCost),
					careDecision(t, 10, c, id, ReverseCost),
				} {
					if _, err := Replay(append(h, bad)); err == nil {
						t.Fatalf("accepted %s", bad.ID)
					}
				}
				h = append(h, markedCareEdit(t, costOp(t, 10, "changed", b, carePosting("second", "45"), version)))
				after := careProjection(t, h)
				changes := CostChanges(before.Costs, after.Costs)
				if p := after.Costs.active[id]; len(changes) != 1 || changes[0].Before.Amount != "40" || changes[0].After.Amount != "45" || len(after.Costs.active) != 1 || !slices.Equal(p.ReceiptIDs, docs) || p.ServiceID != "second" || after.Costs.Operations[id] != "changed" {
					t.Fatalf("changed: %+v %+v", changes, p)
				}
				h = append(h, serviceOp(t, 11, "remove", b, 3, ServiceChange{}, "second"))
				if _, err := Replay(h); err == nil {
					t.Fatal("cancelled billed service without a decision")
				}
				reverse := careDecision(t, 12, b, id, ReverseCost)
				if p := careProjection(t, append(slices.Clone(h), reverse)); len(p.Costs.active) != 0 || len(p.Services.Events) != 0 || len(p.Costs.Receipts()) != len(docs) {
					t.Fatalf("reversed %+v", p.Costs)
				}
				h = append(h, careDecision(t, 12, b, id, KeepCost))
				if p := careProjection(t, h); len(p.Costs.active) != 1 || p.Costs.active[id].ServiceID != "" || len(p.Services.Events) != 0 {
					t.Fatal(p.Costs)
				}
				h = append(h, costOp(t, 13, "detached", b, carePosting("", "46"), "changed"), careMerge(t, 14, c, b), costOp(t, 15, "updated", b, carePosting("", "47"), "detached"))
				p := careProjection(t, h)
				if fee := p.Costs.active[id]; fee.Amount != "47" || fee.ServiceID != "" || !slices.Equal(fee.ReceiptIDs, docs) {
					t.Fatal(fee)
				}
				reverse.Sequence = 16
				p = careProjection(t, append(h, reverse))
				if len(p.Costs.active) != 0 || both && p.Costs.Aliases["fee-a"] != id {
					t.Fatal(p.Costs)
				}
			})
		}
	}
}

func TestMergedPurchasesUseThenCurrentPricePayerAndReceipts(t *testing.T) {
	a, b, c := Target{GearTarget, "a"}, Target{GearTarget, "b"}, Target{GearTarget, "c"}
	charge := func(seq int64, id string, target Target, payer, amount, prev string) Operation {
		return costOp(t, seq, id, target, CostChange{Posting: &CostEntry{Kind: CostPurchase, State: CostBooked, Amount: amount, Currency: "EUR", PayerGearID: payer, ReceiptIDs: []string{"proof-" + id}}}, prev)
	}
	h := append(careHistory(t, a, b, c), charge(4, "left", a, a.ID, "40", ""), charge(5, "right", b, b.ID, "40", ""), charge(6, "third", c, c.ID, "45", ""),
		careMerge(t, 7, a, b, carePair("left", "right", "same")), markedCareEdit(t, charge(8, "price", b, c.ID, "45", "right")),
		careMerge(t, 9, c, b, carePair("third", "right", "same")), charge(10, "revised", b, b.ID, "50", "price"))
	p := careProjection(t, h)
	if fee := p.Costs.active["right"]; len(p.Costs.active) != 1 || fee.Amount != "50" || fee.PayerGearID != b.ID || len(fee.ReceiptIDs) != 5 || len(fee.SourceIDs) != 5 || p.Costs.Operations["right"] != "revised" {
		t.Fatal(p.Costs)
	}
	p = careProjection(t, append(h, costOp(t, 11, "cancel", b, CostChange{}, "revised")))
	if len(p.Costs.active) != 0 || len(p.Costs.Receipts()) != 5 {
		t.Fatal(p.Costs)
	}
	invalid := slices.Clone(h)
	invalid[5] = charge(6, "third", c, c.ID, "40", "")
	if _, err := Replay(invalid); err == nil {
		t.Fatal("paired third posting against the uncorrected price")
	}
}

func TestMergedServicePostingKeepsSplitAndFundingConstraints(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	h := append(careHistory(t, a, b),
		costOp(t, 3, "split", a, CostChange{Receipt: &CostReceipt{ID: "receipt", Amount: "60", Currency: "EUR", Split: true}}, ""),
		costOp(t, 4, "fee", a, carePosting("", "40", "receipt"), ""),
		costOp(t, 5, "share", a, carePosting("", "20", "receipt"), ""),
		careMerge(t, 6, a, b))
	careProjection(t, h)
	if _, err := Replay(append(h, costOp(t, 7, "invalid", b, carePosting("", "45"), "fee"))); err == nil {
		t.Fatal("corrected through split constraint")
	}
	h = append(h, costOp(t, 7, "changed", b, carePosting("", "45"), "fee"), costOp(t, 8, "balanced", b, carePosting("", "15"), "share"))
	p := careProjection(t, h)
	if len(p.Costs.active) != 2 || len(p.Costs.active["fee"].ReceiptIDs) != 1 {
		t.Fatal(p.Costs)
	}
}

func TestMergedImportedChargeRetainsProofAfterCancellation(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	ref := LegacyReference{legacyEvent, "entry"}
	legacy := &Takeover{At: serviceAt(5), Evidence: LegacyEvidence{
		Services: LegacyServices{Events: []LegacyServiceEvent{{ID: ref.ID, At: serviceAt(3), PartID: a.ID, ReceiptIDs: []string{"invoice"}}}},
		Costs:    []LegacyCost{{Record: ref, PartID: a.ID, ServiceID: ref.ID, Hundredths: 4000, Currency: "EUR", Storage: true, Date: "2026-01-01"}},
	}}
	c := carePosting("", "45")
	c.Posting.Legacy = &ref
	c.Posting.LegacyServiceID = ref.ID
	h := []Operation{careMerge(t, 1, a, b), markedCareEdit(t, costOp(t, 2, "change", b, c, ""))}
	p, err := replayCareHistory(h, legacy)
	if got := p.Costs.active[ref.JournalID()]; err != nil || got.Amount != "45" || got.Target != b || !slices.Equal(got.ReceiptIDs, []string{"invoice"}) {
		t.Fatal(err, got)
	}
	p, err = replayCareHistory(append(h, markedCareEdit(t, costOp(t, 3, "remove", b, CostChange{}, "change"))), legacy)
	if err != nil || len(p.Costs.active) != 0 || len(p.Costs.Receipts()) != 1 {
		t.Fatal(err, p.Costs)
	}
}

func TestKeptChargeMergedIntoAnotherPosting(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	h := append(careHistory(t, a, b),
		serviceOp(t, 3, "service", a, 1, ServiceChange{Event: &ServiceWork{Description: "Check"}}, ""),
		costOp(t, 4, "left", a, carePosting("service", "40", "proof-a"), ""),
		serviceOp(t, 5, "remove", a, 2, ServiceChange{}, "service"),
		costOp(t, 6, "keep", a, CostChange{Decision: &CostDecision{PostingID: "left", Action: KeepCost}}, ""),
		costOp(t, 7, "right", b, carePosting("", "40", "proof-b"), ""),
		careMerge(t, 8, a, b, carePair("left", "right", "same")))
	before := careProjection(t, h)
	h = append(h, serviceOp(t, 9, "later", b, 9, careTask("Inspect"), ""))
	after := careProjection(t, h)
	if len(CostChanges(before.Costs, after.Costs)) != 0 || after.Costs.Aliases["left"] != "right" {
		t.Fatal(after.Costs)
	}
	if _, err := Replay(append(h, careDecision(t, 10, b, "left", ReverseCost))); err == nil {
		t.Fatal("accepted a new decision on the merged evidence")
	}
	h = append(h, markedCareEdit(t, costOp(t, 10, "edit", b, carePosting("", "45"), "right")))
	l := careProjection(t, h).Costs
	if p := l.active["right"]; len(l.active) != 1 || p.Amount != "45" || p.ServiceID != "" || !slices.Equal(p.ReceiptIDs, []string{"proof-a", "proof-b"}) {
		t.Fatal(l)
	}
	l = careProjection(t, append(h, careDecision(t, 11, b, "right", ReverseCost))).Costs
	if len(l.active) != 0 || len(l.Receipts()) != 2 {
		t.Fatal(l)
	}
}

func TestKeptImportedChargeAfterFurtherMergeAndRestore(t *testing.T) {
	a, b, c := Target{PartTarget, "a"}, Target{PartTarget, "b"}, Target{PartTarget, "c"}
	ref := LegacyReference{legacyEvent, "source"}
	legacy := &Takeover{At: serviceAt(2), Evidence: LegacyEvidence{
		Services: LegacyServices{Events: []LegacyServiceEvent{{ID: ref.ID, PartID: a.ID, At: serviceAt(1), ReceiptIDs: []string{"invoice"}}}},
		Costs:    []LegacyCost{{Record: ref, PartID: a.ID, ServiceID: ref.ID, Hundredths: 4000, Currency: "EUR", Date: "2026-01-01"}},
	}, CostDefaults: []LegacyCostDefault{{Record: ref, Storage: true, PayerBasis: "stock"}}}
	for _, target := range []Target{a, b, c} {
		legacy.Inventory = append(legacy.Inventory, *mergeTestIdentity(target, "bike.chain").Identity)
	}
	takeover := mergeTestOp(t, 1, "initial", legacy.At, "takeover", Target{"account", "owner"}, Effects{Legacy: legacy, Zone: "UTC"})
	takeover.Source = "legacy"
	pair := ConversionChoice{Source: ref, Target: LegacyReference{operationRecord, "primary"}, Decision: "same"}
	h := []Operation{takeover, serviceOp(t, 2, "primary", b, 2, ServiceChange{Event: &ServiceWork{Description: "Check"}}, ""),
		careMerge(t, 3, a, b, pair), markedCareEdit(t, serviceOp(t, 4, "remove", b, 4, ServiceChange{}, "primary")),
		careDecision(t, 5, b, ref.JournalID(), KeepCost), careMerge(t, 6, c, b)}
	before := careProjection(t, h)
	h = append(h, serviceOp(t, 7, "later", b, 7, careTask("Inspect"), ""))
	after := careProjection(t, h)
	if len(CostChanges(before.Costs, after.Costs)) != 0 || len(after.Services.Events) != 0 {
		t.Fatal(after.Costs, after.Services.Events)
	}
	for i, op := range h {
		mapped, err := RemapOperation(op, func(kind, id string) (string, error) { return "new-" + id, nil })
		if err != nil {
			t.Fatal(err)
		}
		h[i] = mapped
	}
	ref.ID, b.ID = "new-source", "new-b"
	restored := careProjection(t, h)
	if p := restored.Costs.active[ref.JournalID()]; p.Target != b || p.ServiceID != "" || p.Amount != "40" || !p.Storage || !slices.Equal(p.ReceiptIDs, []string{"new-invoice"}) {
		t.Fatal(p)
	}
	change := carePosting("", "45")
	change.Posting.Legacy = &ref
	h = append(h, markedCareEdit(t, costOp(t, 8, "edited", b, change, "")))
	l := careProjection(t, h).Costs
	if p := l.active[ref.JournalID()]; len(l.active) != 1 || p.Amount != "45" || p.ServiceID != "" || !slices.Equal(p.ReceiptIDs, []string{"new-invoice"}) {
		t.Fatal(l)
	}
	l = careProjection(t, append(h, careDecision(t, 9, b, ref.JournalID(), ReverseCost))).Costs
	if len(l.active) != 0 || len(l.Receipts()) != 1 {
		t.Fatal(l)
	}
}

func TestAccountDecisionsOnlyAffectStockPurchases(t *testing.T) {
	a, b, account := Target{PartTarget, "a"}, Target{PartTarget, "b"}, Target{"account", "owner"}
	h := append(careHistory(t, a, b),
		serviceOp(t, 3, "service", a, 1, ServiceChange{Event: &ServiceWork{Description: "Check"}}, ""),
		costOp(t, 4, "charge", a, carePosting("service", "40"), ""), careMerge(t, 5, a, b))
	p := careProjection(t, h)
	decision := func(id string, action CostCancellation) Operation {
		return costOp(t, 7, "choice", account, CostChange{Decision: &CostDecision{PostingID: id, Action: action}}, "")
	}
	for _, action := range []CostCancellation{KeepCost, ReverseCost} {
		d := decision("charge", action)
		if err := p.Corrections().Prepare([]Operation{d}); err == nil {
			t.Fatalf("allowed account to %s an item's posting", action)
		}
	}
	if _, err := Replay(append(h, markedCareEdit(t, decision("charge", ReverseCost)))); err == nil {
		t.Fatal("accepted marked account decision on merged posting")
	}
	stock := costOp(t, 6, "stock", account, CostChange{Posting: &CostEntry{Kind: CostPurchase, State: CostBooked, Amount: "15", Currency: "EUR", Storage: true}}, "")
	d := decision("stock", ReverseCost)
	batch := []Operation{stock, d}
	if err := p.Corrections().Prepare(batch); err != nil {
		t.Fatal(err)
	}
	if l := careProjection(t, append(h, batch...)).Costs; !l.reversed["stock"] || l.active["charge"].Target != b {
		t.Fatal(l)
	}
	batch = []Operation{costOp(t, 6, "item", b, carePosting("", "30"), ""), decision("item", ReverseCost)}
	if err := p.Corrections().Prepare(batch); err == nil {
		t.Fatal("allowed account to reverse an item posting in the same request")
	}
	h = append(h, stock)
	p = careProjection(t, h)
	batch = []Operation{d}
	if err := p.Corrections().Prepare(batch); err != nil {
		t.Fatal(err)
	}
	if l := careProjection(t, append(h, batch...)).Costs; !l.reversed["stock"] || l.active["charge"].Target != b {
		t.Fatal(l)
	}
}

func TestLegacyAccountReversalPrecedesPairing(t *testing.T) {
	a, b := Target{PartTarget, "a"}, Target{PartTarget, "b"}
	work := ServiceChange{Event: &ServiceWork{Description: "Check"}}
	h := append(careHistory(t, a, b),
		serviceOp(t, 3, "left", a, 1, work, ""), serviceOp(t, 4, "right", b, 2, work, ""),
		costOp(t, 5, "fee-a", a, carePosting("left", "40"), ""), costOp(t, 6, "fee-b", b, carePosting("right", "40"), ""),
		careMerge(t, 7, a, b, carePair("left", "right", "same")),
		costOp(t, 8, "old", Target{"account", "owner"}, CostChange{Decision: &CostDecision{PostingID: "fee-b", Action: ReverseCost}}, ""))
	l := careProjection(t, h).Costs
	if len(l.active) != 1 || l.active["fee-a"].ServiceID != "right" || !l.reversed["fee-b"] {
		t.Fatal(l)
	}
	h = append(h, markedCareEdit(t, costOp(t, 9, "adjust", b, carePosting("right", "45"), "fee-a")))
	l = careProjection(t, h).Costs
	if len(l.active) != 1 || l.active["fee-a"].Amount != "45" || !l.reversed["fee-b"] {
		t.Fatal(l)
	}
}
