package workshop

import (
	"testing"
	"time"
)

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
