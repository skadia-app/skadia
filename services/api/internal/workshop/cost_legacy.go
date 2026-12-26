package workshop

import (
	"fmt"
	"math/big"

	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// Preserve unknown payers and currencies rather than borrowing either from
// the current mount. The takeover completes them only from evidence of the
// account (ApplyLegacyCostDefaults). A document amount alone is evidence
// awaiting review.
func (b *costReplay) importCosts(rows []LegacyCost, zone string, events []LegacyServiceEvent) error {
	loc, err := LoadZone(zone)
	if err != nil {
		return err
	}
	seen := map[LegacyReference]bool{}
	links := map[string][]string{}
	for _, v := range rows {
		ref := v.Record
		if seen[ref] || ref.ID == "" {
			return fmt.Errorf("invalid legacy cost identity")
		}
		seen[ref] = true
		amount := costDecimal(big.NewRat(v.Hundredths, 100), 2)
		if v.Hundredths < 0 {
			amount = ""
		}
		if ref.Kind == legacyDocument {
			b.receipts[ref.ID] = CostReceipt{ID: ref.ID, Amount: amount, Currency: v.Currency, Ambiguous: true}
			if v.ServiceID != "" {
				links[v.ServiceID] = append(links[v.ServiceID], ref.ID)
			}
			continue
		}
		p := CostPosting{ID: ref.JournalID(), Kind: CostPurchase, State: CostBooked, PayerGearID: v.GearID, Storage: v.Storage,
			Amount: amount, Currency: v.Currency, ServiceID: v.ServiceID, SourceIDs: []string{ref.JournalID()}}
		if amount == "" {
			p.State = CostAmbiguous
		}
		switch ref.Kind {
		case GearTarget:
			p.Target = Target{GearTarget, v.GearID}
		case legacyComponent, legacyEvent:
			p.Target = Target{PartTarget, v.PartID}
			if ref.Kind == legacyEvent {
				p.Kind = CostService
			}
		default:
			return fmt.Errorf("unknown cost source")
		}
		if v.Date != "" {
			at, end, err := timezone.CivilRange(v.Date, v.Date, loc)
			if err == nil && at.Before(end) {
				p.At = at.UTC()
			}
		}
		b.postings[p.ID] = p
	}
	for _, e := range events {
		links[e.ID] = unionIDs(links[e.ID], e.ReceiptIDs)
		if len(links[e.ID]) == 0 {
			continue
		}
		id := LegacyReference{Kind: legacyEvent, ID: e.ID}.JournalID()
		if _, ok := b.postings[id]; !ok {
			// Keep even invoices without an extracted amount in the cancellation
			// decision. The invoice is not an implicit service charge.
			b.postings[id] = CostPosting{ID: id, Kind: CostService, State: CostUnknownPrice, Target: Target{PartTarget, e.PartID},
				ServiceID: e.ID, At: e.At, SourceIDs: []string{id}}
		}
	}
	for id, p := range b.postings {
		p.ReceiptIDs = links[p.ServiceID]
		b.postings[id] = p
	}
	return nil
}
