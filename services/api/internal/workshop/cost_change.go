package workshop

import (
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

// The operation provides the booking instant and subject. A native posting
// keeps its first operation ID across corrections. A receipt can document
// many service entries, independently of whether it is itself a charge.
type CostChange struct {
	Posting   *CostEntry     `json:"posting,omitempty"`
	Receipt   *CostReceipt   `json:"receipt,omitempty"`
	Decision  *CostDecision  `json:"decision,omitempty"`
	Duplicate *CostDuplicate `json:"duplicate,omitempty"`
}

type CostEntry struct {
	Kind             CostKind         `json:"kind"`
	State            CostState        `json:"state"`
	PayerGearID      string           `json:"payerGearId,omitempty"`
	Storage          bool             `json:"storage,omitempty"`
	Amount           string           `json:"amount,omitempty"`
	Currency         string           `json:"currency,omitempty"`
	ServiceID        string           `json:"serviceId,omitempty"`
	LegacyServiceID  string           `json:"legacyServiceId,omitempty"`
	FundingPostingID string           `json:"fundingPostingId,omitempty"`
	ChargeReceiptID  string           `json:"chargeReceiptId,omitempty"`
	ReceiptIDs       []string         `json:"receiptIds,omitempty"`
	Legacy           *LegacyReference `json:"legacy,omitempty"`
}

type CostDecision struct {
	PostingID string           `json:"postingId"`
	Action    CostCancellation `json:"action"`
}

// Stock purchases have no item as their subject in the ledger.
func (op Operation) costSubject() Target {
	if op.Target.Kind == "account" {
		return Target{}
	}
	return op.Target
}

func (op Operation) checkPostingTarget(p CostPosting, legacy bool) error {
	if p.ID != "" && (p.Target == op.costSubject() || legacy && op.Target.Kind == "account") {
		return nil
	}
	return contradiction(fmt.Errorf("unknown or unrelated posting decision"), op.entry())
}

// Older journals allowed account decisions on individual items. Check new
// requests here, including references to stock purchases in the same batch.
func (c Corrections) checkCostDecision(op Operation, change *CostChange, earlier []Operation) error {
	if change == nil || change.Decision == nil || op.Target.Kind != "account" {
		return nil
	}
	id := change.Decision.PostingID
	p, ok := c.p.Costs.active[id]
	if !ok && slices.ContainsFunc(earlier, func(prior Operation) bool {
		return prior.ID == id && prior.Kind == "cost" && prior.Target == op.Target
	}) {
		return nil
	}
	return op.checkPostingTarget(p, false)
}

func (e CostEntry) posting(op Operation) CostPosting {
	p := CostPosting{ID: op.ID, Target: op.costSubject(), At: op.At.UTC(), Kind: e.Kind, State: e.State,
		PayerGearID: e.PayerGearID, Storage: e.Storage, Amount: e.Amount, Currency: e.Currency,
		ServiceID: e.ServiceID, FundingPostingID: e.FundingPostingID, ChargeReceiptID: e.ChargeReceiptID, ReceiptIDs: e.ReceiptIDs}
	if e.LegacyServiceID != "" {
		p.ServiceID = e.LegacyServiceID
	}
	if e.Legacy != nil {
		p.ID = e.Legacy.JournalID()
	}
	return p
}

func (c *CostChange) Validate(op Operation) error {
	if c == nil || op.Kind != "cost" || op.ID == "" || op.At.IsZero() || op.Target.ID == "" || !op.Target.valid() && op.Target.Kind != "account" {
		return fmt.Errorf("invalid cost operation")
	}
	n := 0
	for _, yes := range []bool{c.Posting != nil, c.Receipt != nil, c.Decision != nil, c.Duplicate != nil} {
		if yes {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("expected exactly one cost action")
	}
	switch {
	case c.Posting != nil:
		e := c.Posting
		if e.ServiceID != "" && e.LegacyServiceID != "" || e.Kind == CostDocument && e.State != CostBooked ||
			op.Target.Kind == "account" && (e.Kind != CostPurchase || !e.Storage) {
			return fmt.Errorf("invalid posting references")
		}
		if r := e.Legacy; r != nil && (r.ID == "" || !legacyCostKind(r.Kind)) {
			return fmt.Errorf("invalid posting source")
		}
		if e.FundingPostingID != "" && e.Kind != CostPurchase {
			return fmt.Errorf("only material withdrawals can use an earlier purchase")
		}
		return ValidateNewCostPosting(e.posting(op))
	case c.Receipt != nil:
		r := *c.Receipt
		if r.ID == "" || r.Ambiguous || normalizeMoney(&r.Amount, &r.Currency) != nil ||
			r.Amount != "" && !currencies.Known(r.Currency) || r.Split && r.Amount == "" {
			return fmt.Errorf("invalid receipt")
		}
	case c.Decision != nil:
		d := c.Decision
		if d.PostingID == "" || d.Action != KeepCost && d.Action != ReverseCost {
			return fmt.Errorf("invalid posting decision")
		}
	case c.Duplicate != nil:
		d := c.Duplicate
		if d.CanonicalID == "" || d.DuplicateID == "" || d.CanonicalID == d.DuplicateID {
			return fmt.Errorf("invalid duplicate decision")
		}
	}
	return nil
}

func legacyCostKind(kind string) bool {
	return kind == GearTarget || kind == legacyComponent || kind == legacyEvent
}

// Only the final component of a legacy posting identity is a database key.
// Native identities refer to the journal and survive an archive restore.
func (c *CostChange) Remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	if p := c.Posting; p != nil {
		r.ref(GearTarget, &p.PayerGearID)
		r.ref(legacyEvent, &p.LegacyServiceID)
		r.service(&p.ServiceID)
		if p.Legacy != nil {
			r.records(p.Legacy)
		}
		r.postings(&p.FundingPostingID)
		r.ref(legacyDocument, &p.ChargeReceiptID)
		r.refs(legacyDocument, p.ReceiptIDs)
	}
	if c.Receipt != nil {
		r.ref(legacyDocument, &c.Receipt.ID)
	}
	if d := c.Decision; d != nil {
		r.postings(&d.PostingID)
	}
	if d := c.Duplicate; d != nil {
		r.postings(&d.CanonicalID, &d.DuplicateID)
	}
	return r.err
}

// CostDocuments includes superseded evidence, since corrections retain
// previous proofs and archive imports must preserve their ownership.
func CostDocuments(history []Operation) ([]string, error) {
	ids := []string{}
	for _, op := range history {
		if op.Kind != "cost" {
			continue
		}
		e, err := DecodeEffects(op)
		if err != nil {
			return nil, err
		}
		c := e.Cost
		if c.Receipt != nil {
			ids = append(ids, c.Receipt.ID)
		}
		if p := c.Posting; p != nil {
			ids = append(ids, p.ReceiptIDs...)
			if p.ChargeReceiptID != "" {
				ids = append(ids, p.ChargeReceiptID)
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
