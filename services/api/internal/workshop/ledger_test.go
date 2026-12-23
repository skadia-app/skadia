package workshop

import (
	"strings"
	"testing"
	"time"
)

func TestLedgerPreservesHistoricalPayerAndCountsProofOnce(t *testing.T) {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	part := Target{Kind: PartTarget, ID: "tire"}
	original := CostPosting{
		ID: "s1-cost", Kind: CostService, State: CostBooked, Target: part, PayerGearID: "gear-a",
		At: at, Amount: "40.00", Currency: "EUR", ServiceID: "s1", ReceiptIDs: []string{"invoice"},
	}
	replacement := original
	replacement.At = at.AddDate(0, 0, 2)
	replacement.PayerGearID = "gear-b"
	corrected, err := CorrectCostPosting(original, replacement)
	if err != nil {
		t.Fatal(err)
	}
	if corrected.PayerGearID != "gear-a" || !corrected.At.Equal(replacement.At) {
		t.Fatalf("correction changed payer or lost date: %+v", corrected)
	}
	in := LedgerInput{Postings: []CostPosting{corrected}, Receipts: []CostReceipt{{ID: "invoice", Amount: "40", Currency: "EUR"}}}
	ledger, err := BuildLedger(in)
	if err != nil {
		t.Fatal(err)
	}
	for gear, want := range map[string]int{"gear-a": 1, "gear-b": 0} {
		got, err := ledger.Costs(CostQuery{Target: Target{Kind: GearTarget, ID: gear}}, UsageIndex{})
		if err != nil || len(got.Totals) != want {
			t.Fatalf("%s: %+v, %v", gear, got, err)
		}
		if want == 1 && got.Totals[0].Amount != "40" {
			t.Fatalf("ambiguous proof duplicated the amount: %+v", got.Totals)
		}
	}

	in.Reversals = []string{"s1-cost"}
	ledger, err = BuildLedger(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ledger.Costs(CostQuery{}, UsageIndex{})
	if err != nil || len(got.Totals) != 0 || len(ledger.Receipts()) != 1 {
		t.Fatalf("reversal dropped proof or retained cost: %+v, %v", got, err)
	}
}

func TestLedgerSplitsAndRetainsDuplicateProvenance(t *testing.T) {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	part := Target{Kind: PartTarget, ID: "chain"}
	in := LedgerInput{
		Postings: []CostPosting{
			{ID: "one", Kind: CostService, State: CostBooked, Target: part, PayerGearID: "a", At: at, Amount: "20.10", Currency: "EUR", ReceiptIDs: []string{"split"}, SourceIDs: []string{"source-1"}},
			{ID: "duplicate", Kind: CostService, State: CostBooked, Target: part, PayerGearID: "a", At: at, Amount: "20.1", Currency: "EUR", ReceiptIDs: []string{"copy"}, SourceIDs: []string{"source-2"}},
			{ID: "two", Kind: CostService, State: CostBooked, Target: part, PayerGearID: "a", At: at, Amount: "39.90", Currency: "EUR", ReceiptIDs: []string{"split"}},
			{ID: "other", Kind: CostPurchase, State: CostBooked, Target: part, Storage: true, At: at, Amount: "10", Currency: "USD"},
			{ID: "original-part", Kind: CostPurchase, State: CostIncluded, Target: part, PayerGearID: "a", At: at},
		},
		Receipts:   []CostReceipt{{ID: "split", Amount: "60", Currency: "EUR", Split: true}, {ID: "copy", Amount: "20.10", Currency: "EUR"}},
		Duplicates: []CostDuplicate{{CanonicalID: "one", DuplicateID: "duplicate"}},
	}
	in.Postings = append(in.Postings, in.Postings[0]) // Replay the original source unchanged.
	ledger, err := BuildLedger(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ledger.Costs(CostQuery{}, UsageIndex{})
	if err != nil || len(got.Totals) != 2 || got.Totals[0].Amount != "60" || got.Totals[1].Amount != "10" {
		t.Fatalf("unexpected totals: %+v, %v", got, err)
	}
	for _, entry := range got.Postings {
		if entry.ID == "duplicate" || entry.ID == "one" && (len(entry.ReceiptIDs) != 2 || len(entry.SourceIDs) != 2) {
			t.Fatalf("duplicate evidence was lost or counted twice: %+v", entry)
		}
		if entry.ID == "original-part" && entry.Amount != "" {
			t.Fatalf("included part was assigned a price: %+v", entry)
		}
	}
	in.Postings[2].Amount = "39.91"
	if _, err := BuildLedger(in); err == nil || !strings.Contains(err.Error(), "split") {
		t.Fatalf("accepted non-balancing split: %v", err)
	}
}

func TestLedgerStockPurchaseDoesNotChargeEachWithdrawal(t *testing.T) {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	part := Target{Kind: PartTarget, ID: "fill"}
	in := LedgerInput{Postings: []CostPosting{
		{ID: "stock", Kind: CostPurchase, State: CostBooked, Storage: true, At: at, Amount: "15", Currency: "EUR"},
		{ID: "withdrawal", Kind: CostPurchase, State: CostIncluded, Target: part, PayerGearID: "a", At: at.Add(time.Hour), FundingPostingID: "stock"},
		{ID: "labor", Kind: CostService, State: CostBooked, Target: part, PayerGearID: "a", At: at, Amount: "4", Currency: "EUR"},
	}}
	ledger, err := BuildLedger(in)
	if err != nil {
		t.Fatal(err)
	}
	gear, err := ledger.Costs(CostQuery{Target: Target{Kind: GearTarget, ID: "a"}}, UsageIndex{})
	if err != nil || len(gear.Totals) != 1 || gear.Totals[0].Amount != "4" {
		t.Fatalf("gear totals: %+v, %v", gear, err)
	}
	account, err := ledger.Costs(CostQuery{}, UsageIndex{})
	if err != nil || len(account.Totals) != 1 || account.Totals[0].Amount != "19" {
		t.Fatalf("account totals: %+v, %v", account, err)
	}
	in.Reversals = []string{"stock"}
	if _, err := BuildLedger(in); err == nil {
		t.Fatal("accepted reversal of a purchase with an active withdrawal")
	}
}

func TestLedgerDistinguishesProofDocumentChargeAndReview(t *testing.T) {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	gear := Target{Kind: GearTarget, ID: "gear"}
	cost := CostPosting{
		ID: "expense", Kind: CostDocument, State: CostBooked, Target: gear, PayerGearID: gear.ID,
		At: at, Amount: "0.000000000000000001", Currency: "EUR", ServiceID: "service", ChargeReceiptID: "invoice",
	}
	in := LedgerInput{Postings: []CostPosting{
		cost,
		{ID: "undated", Kind: CostService, State: CostBooked, Target: gear, PayerGearID: gear.ID, Amount: "1", Currency: "EUR"},
		{ID: "unclear", Kind: CostPurchase, State: CostAmbiguous, Target: gear, PayerGearID: gear.ID, At: at, Currency: "USD", Amount: "12"},
	}, Receipts: []CostReceipt{
		{ID: "invoice", Amount: cost.Amount, Currency: "EUR"},
		{ID: "legacy", Ambiguous: true, Currency: "USD"},
	}}
	ledger, err := BuildLedger(in)
	if err != nil {
		t.Fatal(err)
	}
	// The undated charge belongs to no period; it stays under review
	// without making the period's own total uncertain.
	got, err := ledger.Costs(CostQuery{Target: gear, Start: at, End: at.Add(time.Hour)}, UsageIndex{})
	if err != nil || len(got.Totals) != 1 || got.Totals[0].Amount != cost.Amount || !got.Totals[0].Complete || len(got.Issues) != 2 {
		t.Fatalf("bounded cost review: %+v, %v", got, err)
	}
	all, err := ledger.Costs(CostQuery{}, UsageIndex{})
	if err != nil || len(all.Totals) != 1 || all.Totals[0].Amount != "1.000000000000000001" || len(all.Issues) != 3 {
		t.Fatalf("lifetime cost review: %+v, %v", all, err)
	}
	redundant := cost
	redundant.ID, redundant.Kind, redundant.ChargeReceiptID = "double", CostService, ""
	redundant.ReceiptIDs = []string{"invoice"}
	in.Postings = append(in.Postings, redundant)
	if _, err := BuildLedger(in); err == nil {
		t.Fatal("document and the same service cost were accepted together")
	}
}

// The live shares of a split receipt never exceed it. Only cancelled shares
// leave a part of it open.
func TestLedgerSplitAfterCancellation(t *testing.T) {
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)
	share := func(id, amount, currency string) CostPosting {
		return CostPosting{ID: id, Kind: CostPurchase, State: CostBooked, Storage: true, At: at, Amount: amount, Currency: currency, ReceiptIDs: []string{"bill"}}
	}
	split := CostReceipt{ID: "bill", Amount: "60", Currency: "EUR", Split: true}
	whole := CostReceipt{ID: "bill", Amount: "60", Currency: "EUR"}
	a, b, again := share("a", "20", "EUR"), share("b", "40", "EUR"), share("c", "20", "EUR")
	unpriced := again
	unpriced.State, unpriced.Amount = CostUnknownPrice, ""
	for name, tc := range map[string]struct {
		receipt  CostReceipt
		postings []CostPosting
		reversed []string
		refused  bool
	}{
		"all shares":                       {receipt: split, postings: []CostPosting{a, b}},
		"one share":                        {receipt: split, postings: []CostPosting{b}, refused: true},
		"shares below the receipt":         {receipt: split, postings: []CostPosting{a, share("b", "30", "EUR")}, refused: true},
		"shares above the receipt":         {receipt: split, postings: []CostPosting{a, b, again}, refused: true},
		"one cancelled":                    {receipt: split, postings: []CostPosting{a, b}, reversed: []string{"a"}},
		"all cancelled":                    {receipt: split, postings: []CostPosting{a, b}, reversed: []string{"a", "b"}},
		"recorded anew":                    {receipt: split, postings: []CostPosting{a, b, again}, reversed: []string{"a"}},
		"recorded anew in part":            {receipt: split, postings: []CostPosting{a, b, share("c", "5", "EUR")}, reversed: []string{"a"}},
		"recorded anew above the rest":     {receipt: split, postings: []CostPosting{a, b, share("c", "21", "EUR")}, reversed: []string{"a"}, refused: true},
		"rest above what was cancelled":    {receipt: split, postings: []CostPosting{a, share("b", "30", "EUR")}, reversed: []string{"a"}, refused: true},
		"new share in another currency":    {receipt: split, postings: []CostPosting{a, b, share("c", "20", "USD")}, reversed: []string{"a"}, refused: true},
		"new share without a price":        {receipt: split, postings: []CostPosting{a, b, unpriced}, reversed: []string{"a"}, refused: true},
		"cancelled in another currency":    {receipt: split, postings: []CostPosting{share("a", "20", "USD"), b, again}, reversed: []string{"a"}},
		"dissolved with one share":         {receipt: whole, postings: []CostPosting{a, share("b", "60", "EUR")}, reversed: []string{"a"}},
		"dissolved without a share":        {receipt: whole, postings: []CostPosting{a, b}, reversed: []string{"a", "b"}},
		"dissolved with two shares":        {receipt: whole, postings: []CostPosting{a, b}, refused: true},
		"split anew after all cancelled":   {receipt: split, postings: []CostPosting{a, b, again, share("d", "40", "EUR")}, reversed: []string{"a", "b"}},
		"booked whole after all cancelled": {receipt: whole, postings: []CostPosting{a, b, share("c", "60", "EUR")}, reversed: []string{"a", "b"}},
	} {
		_, err := BuildLedger(LedgerInput{Receipts: []CostReceipt{tc.receipt}, Postings: tc.postings, Reversals: tc.reversed})
		if (err != nil) != tc.refused {
			t.Errorf("%s: %v", name, err)
		}
	}
}
