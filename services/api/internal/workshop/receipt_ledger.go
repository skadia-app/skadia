package workshop

import (
	"maps"
	"math/big"
	"slices"
	"time"
)

// Purchased reports whether a purchase of the item is recorded and not reversed,
// whatever is known about its price.
func (l CostLedger) Purchased(t Target) bool {
	for _, p := range l.active {
		bought := p.Target == t || p.Target == (Target{}) && !p.Storage && t == (Target{GearTarget, p.PayerGearID})
		if p.Kind == CostPurchase && bought {
			return true
		}
	}
	return false
}

// Charged reports whether a booking that is not reversed refers to the receipt.
func (l CostLedger) Charged(receiptID string) bool {
	for _, p := range l.active {
		if slices.Contains(p.ReceiptIDs, receiptID) {
			return true
		}
	}
	return false
}

// receiptBookings is what the bookings of one receipt say together.
type receiptBookings struct {
	sum   *big.Rat // nil without an amount
	mixed bool     // another currency as well
	onDay bool
}

// SimilarReceipt returns a receipt with the amount that has a booking on the
// day. A receipt without an amount counts as the sum of its bookings. Whether its
// document still exists does not matter.
func (l CostLedger) SimilarReceipt(amount, currency string, onDay func(time.Time) bool) (id string, ok bool) {
	receipts := map[string]receiptBookings{}
	for _, p := range l.active {
		for _, id := range p.ReceiptIDs {
			receipts[id] = receipts[id].with(p, currency, onDay)
		}
	}
	want := costAmount(amount)
	for _, id := range slices.Sorted(maps.Keys(receipts)) {
		b := receipts[id]
		if r := l.receipts[id]; r.Amount != "" {
			b.sum, b.mixed = costAmount(r.Amount), r.Currency != currency
		}
		if b.onDay && b.sum != nil && !b.mixed && b.sum.Cmp(want) == 0 {
			return id, true
		}
	}
	return "", false
}

func (b receiptBookings) with(p CostPosting, currency string, onDay func(time.Time) bool) receiptBookings {
	b.onDay = b.onDay || !p.At.IsZero() && onDay(p.At)
	if p.State != CostBooked {
		return b
	}
	if b.sum == nil {
		b.sum = new(big.Rat)
	}
	b.sum.Add(b.sum, costAmount(p.Amount))
	b.mixed = b.mixed || p.Currency != currency
	return b
}
