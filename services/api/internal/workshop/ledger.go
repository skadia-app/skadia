package workshop

import (
	"cmp"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

type CostKind string

const (
	CostPurchase CostKind = "purchase"
	CostService  CostKind = "service"
	CostDocument CostKind = "document"
)

type CostState string

const (
	CostBooked       CostState = "booked"
	CostIncluded     CostState = "included"
	CostUnknownPrice CostState = "unknownPrice"
	CostAmbiguous    CostState = "ambiguous"
)

// CostPosting records the subject separately from the original payer. An
// account-wide stock purchase can have no individual subject. A booked legacy
// fact can be undated or lack a known payer or currency pending reconciliation.
type CostPosting struct {
	ID               string    `json:"id"`
	Kind             CostKind  `json:"kind"`
	State            CostState `json:"state"`
	Target           Target    `json:"target,omitzero"`
	PayerGearID      string    `json:"payerGearId,omitempty"`
	Storage          bool      `json:"storage,omitempty"`
	At               time.Time `json:"at,omitzero"`
	Amount           string    `json:"amount,omitempty"`
	Currency         string    `json:"currency,omitempty"`
	ServiceID        string    `json:"serviceId,omitempty"`
	FundingPostingID string    `json:"fundingPostingId,omitempty"`
	ChargeReceiptID  string    `json:"chargeReceiptId,omitempty"`
	ReceiptIDs       []string  `json:"receiptIds,omitempty"`
	SourceIDs        []string  `json:"sourceIds,omitempty"`
}

// CostReceipt describes a durable document owned by the account. Split means
// its linked postings explicitly allocate the stated expense. Other links
// simply provide evidence. Ambiguous retains an unclassified legacy receipt.
type CostReceipt struct {
	ID        string `json:"id"`
	Amount    string `json:"amount,omitempty"`
	Currency  string `json:"currency,omitempty"`
	Split     bool   `json:"split,omitempty"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
}

type CostDuplicate struct {
	CanonicalID string `json:"canonicalId"`
	DuplicateID string `json:"duplicateId"`
}

type LedgerInput struct {
	Postings   []CostPosting   `json:"postings"`
	Receipts   []CostReceipt   `json:"receipts"`
	Duplicates []CostDuplicate `json:"duplicates,omitempty"`
	Reversals  []string        `json:"reversals,omitempty"`
}

type Ledger struct {
	postings []CostPosting
	byTarget map[Target][]CostPosting
	receipts map[string]CostReceipt
	reversed map[string]bool
}

// BuildLedger projects one account's current fact versions and confirmed
// duplicate decisions. The caller verifies ownership and journals corrections
// and reversals atomically with the related workshop operations.
func BuildLedger(input LedgerInput) (Ledger, error) {
	ledger := Ledger{receipts: make(map[string]CostReceipt), reversed: make(map[string]bool)}
	for _, receipt := range input.Receipts {
		if receipt.ID == "" || (receipt.Split && receipt.Ambiguous) {
			return Ledger{}, fmt.Errorf("invalid receipt %q", receipt.ID)
		}
		if err := normalizeMoney(&receipt.Amount, &receipt.Currency); err != nil {
			return Ledger{}, fmt.Errorf("receipt %q: %w", receipt.ID, err)
		}
		if previous, ok := ledger.receipts[receipt.ID]; ok && previous != receipt {
			return Ledger{}, fmt.Errorf("conflicting receipt %q", receipt.ID)
		}
		ledger.receipts[receipt.ID] = receipt
	}

	postings := make(map[string]CostPosting)
	for _, raw := range input.Postings {
		p, err := normalizePosting(raw)
		if err != nil {
			return Ledger{}, fmt.Errorf("posting %q: %w", raw.ID, err)
		}
		if previous, ok := postings[p.ID]; ok && !samePosting(previous, p) {
			return Ledger{}, fmt.Errorf("conflicting posting %q", p.ID)
		}
		postings[p.ID] = p
	}
	aliases, err := resolveCostDuplicates(postings, input.Duplicates)
	if err != nil {
		return Ledger{}, err
	}
	for _, id := range input.Reversals {
		canonical, ok := aliases[id]
		if !ok {
			return Ledger{}, fmt.Errorf("unknown reversal target %q", id)
		}
		ledger.reversed[canonical] = true
	}

	sources := make(map[string]string)
	for _, id := range slices.Sorted(maps.Keys(postings)) {
		p := postings[id]
		if p.FundingPostingID != "" {
			funding, ok := postings[aliases[p.FundingPostingID]]
			if !ok || funding.Kind != CostPurchase || funding.State == CostIncluded ||
				(!funding.At.IsZero() && !p.At.IsZero() && funding.At.After(p.At)) {
				return Ledger{}, fmt.Errorf("invalid funding purchase for %q", id)
			}
			if ledger.reversed[funding.ID] && !ledger.reversed[aliases[id]] {
				return Ledger{}, fmt.Errorf("reversed funding purchase %q has an active withdrawal %q", funding.ID, id)
			}
			p.FundingPostingID = funding.ID
		}
		for _, source := range p.SourceIDs {
			if prior, ok := sources[source]; ok && prior != aliases[id] {
				return Ledger{}, fmt.Errorf("unresolved posting source %q", source)
			}
			sources[source] = aliases[id]
		}
		postings[id] = p
	}

	combined := make(map[string]CostPosting)
	for _, id := range slices.Sorted(maps.Keys(postings)) {
		p, canonical := postings[id], postings[aliases[id]]
		if !sameCost(canonical, p) {
			return Ledger{}, fmt.Errorf("posting %q disagrees with confirmed duplicate %q", id, canonical.ID)
		}
		if prior, ok := combined[canonical.ID]; ok {
			canonical = prior
		}
		if canonical.ServiceID == "" {
			canonical.ServiceID = p.ServiceID
		} else if p.ServiceID != "" && canonical.ServiceID != p.ServiceID {
			return Ledger{}, fmt.Errorf("duplicate posting %q refers to a different service", id)
		}
		canonical.ReceiptIDs = unionIDs(canonical.ReceiptIDs, p.ReceiptIDs)
		canonical.SourceIDs = unionIDs(canonical.SourceIDs, p.SourceIDs)
		combined[canonical.ID] = canonical
	}
	for _, p := range combined {
		ledger.postings = append(ledger.postings, p)
	}
	slices.SortFunc(ledger.postings, func(a, b CostPosting) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID))
	})
	if err := ledger.validateReceiptLinks(); err != nil {
		return Ledger{}, err
	}
	ledger.byTarget = make(map[Target][]CostPosting)
	for _, p := range ledger.postings {
		if p.Target.Kind == PartTarget {
			ledger.byTarget[p.Target] = append(ledger.byTarget[p.Target], p)
		}
		if p.PayerGearID != "" {
			payer := Target{Kind: GearTarget, ID: p.PayerGearID}
			ledger.byTarget[payer] = append(ledger.byTarget[payer], p)
		}
	}
	return ledger, nil
}

func resolveCostDuplicates(postings map[string]CostPosting, duplicates []CostDuplicate) (map[string]string, error) {
	parents := make(map[string]string)
	for _, d := range duplicates {
		if postings[d.CanonicalID].ID == "" || postings[d.DuplicateID].ID == "" || d.CanonicalID == d.DuplicateID {
			return nil, fmt.Errorf("invalid duplicate decision for %q", d.DuplicateID)
		}
		if prior, ok := parents[d.DuplicateID]; ok && prior != d.CanonicalID {
			return nil, fmt.Errorf("competing duplicate decisions for %q", d.DuplicateID)
		}
		parents[d.DuplicateID] = d.CanonicalID
	}
	aliases := make(map[string]string, len(postings))
	for id := range postings {
		var chain []string
		cursor := id
		for {
			if canonical, ok := aliases[cursor]; ok {
				if canonical == "" {
					return nil, fmt.Errorf("duplicate decisions form a cycle")
				}
				cursor = canonical
				break
			}
			parent, ok := parents[cursor]
			if !ok {
				aliases[cursor] = cursor
				break
			}
			aliases[cursor] = ""
			chain = append(chain, cursor)
			cursor = parent
		}
		for _, alias := range chain {
			aliases[alias] = cursor
		}
	}
	return aliases, nil
}

func normalizePosting(p CostPosting) (CostPosting, error) {
	if p.ID == "" || (!p.Target.valid() && p.Target != (Target{})) || (p.Storage && p.PayerGearID != "") {
		return CostPosting{}, fmt.Errorf("invalid ID, subject, or payer")
	}
	switch p.Kind {
	case CostPurchase, CostService, CostDocument:
	default:
		return CostPosting{}, fmt.Errorf("unknown cost kind %q", p.Kind)
	}
	if p.ServiceID != "" && p.Kind == CostPurchase {
		return CostPosting{}, fmt.Errorf("a purchase cannot reference a service")
	}
	if p.FundingPostingID != "" && (p.State != CostIncluded || p.FundingPostingID == p.ID) {
		return CostPosting{}, fmt.Errorf("a withdrawal from an existing purchase must be included")
	}
	if (p.ChargeReceiptID != "") != (p.Kind == CostDocument) {
		return CostPosting{}, fmt.Errorf("a document cost requires its source receipt")
	}
	p.At = p.At.UTC()
	if err := normalizeMoney(&p.Amount, &p.Currency); err != nil {
		return CostPosting{}, err
	}
	switch p.State {
	case CostBooked:
		if p.Amount == "" {
			return CostPosting{}, fmt.Errorf("booked cost requires an amount")
		}
	case CostIncluded, CostUnknownPrice:
		if p.Amount != "" {
			return CostPosting{}, fmt.Errorf("%s cost cannot have an amount", p.State)
		}
	case CostAmbiguous:
	default:
		return CostPosting{}, fmt.Errorf("unknown cost state %q", p.State)
	}
	p.ReceiptIDs = unionIDs(nil, p.ReceiptIDs)
	p.SourceIDs = unionIDs(nil, p.SourceIDs)
	if slices.Contains(p.ReceiptIDs, "") || slices.Contains(p.SourceIDs, "") {
		return CostPosting{}, fmt.Errorf("empty evidence reference")
	}
	if p.ChargeReceiptID != "" {
		p.ReceiptIDs = unionIDs(p.ReceiptIDs, []string{p.ChargeReceiptID})
	}
	return p, nil
}

// ValidateNewCostPosting requires the information needed for a new expense.
// BuildLedger also accepts preserved legacy facts that need review.
func ValidateNewCostPosting(p CostPosting) error {
	p, err := normalizePosting(p)
	if err != nil {
		return err
	}
	if p.State == CostAmbiguous {
		return fmt.Errorf("new posting cannot be ambiguous")
	}
	if p.State == CostBooked && (p.At.IsZero() || !currencies.Known(p.Currency) || (p.PayerGearID == "" && !p.Storage)) {
		return fmt.Errorf("new expense requires a date, currency, and payer")
	}
	return nil
}

func sameCost(a, b CostPosting) bool {
	return a.Kind == b.Kind && a.State == b.State && a.Target == b.Target &&
		a.PayerGearID == b.PayerGearID && a.Storage == b.Storage && a.At.Equal(b.At) &&
		a.Amount == b.Amount && a.Currency == b.Currency && a.FundingPostingID == b.FundingPostingID
}

func samePosting(a, b CostPosting) bool {
	return sameCost(a, b) && a.ServiceID == b.ServiceID && a.ChargeReceiptID == b.ChargeReceiptID &&
		slices.Equal(a.ReceiptIDs, b.ReceiptIDs) && slices.Equal(a.SourceIDs, b.SourceIDs)
}

// unionIDs merges two lists of references, sorted and without repeats.
func unionIDs(a, b []string) []string {
	ids := slices.Concat(a, b)
	slices.Sort(ids)
	return slices.Compact(ids)
}

func normalizeMoney(amount, code *string) error {
	*code = strings.ToUpper(strings.TrimSpace(*code))
	if *amount == "" {
		return nil
	}
	whole, fraction, hasFraction := strings.Cut(*amount, ".")
	if !decimalDigits(whole, 38) || (hasFraction && !decimalDigits(fraction, 18)) {
		return fmt.Errorf("amount must be a nonnegative decimal with at most 38 integer and 18 fractional digits")
	}
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	fraction = strings.TrimRight(fraction, "0")
	*amount = whole
	if fraction != "" {
		*amount += "." + fraction
	}
	return nil
}

func decimalDigits(s string, maxDigits int) bool {
	return len(s) > 0 && len(s) <= maxDigits && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

func costAmount(amount string) *big.Rat {
	value, _ := new(big.Rat).SetString(amount)
	return value
}

func costDecimal(amount *big.Rat, scale int) string {
	s := amount.FloatString(scale)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

func (l Ledger) validateReceiptLinks() error {
	links := make(map[string][]CostPosting)
	for _, p := range l.postings {
		for _, id := range p.ReceiptIDs {
			if _, ok := l.receipts[id]; !ok {
				return fmt.Errorf("posting %q references unknown receipt %q", p.ID, id)
			}
			links[id] = append(links[id], p)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(l.receipts)) {
		r, attached := l.receipts[id], links[id]
		if !r.Split {
			booked, directCharges := 0, 0
			for _, p := range attached {
				if l.reversed[p.ID] || p.State != CostBooked {
					continue
				}
				booked++
				if p.ChargeReceiptID == id {
					directCharges++
					if r.Ambiguous || (r.Amount != "" && r.Amount != p.Amount) || (r.Currency != "" && r.Currency != p.Currency) {
						return fmt.Errorf("receipt %q has an unresolved direct charge", id)
					}
				}
			}
			if booked > 1 && (directCharges > 0 || !r.Ambiguous) {
				return fmt.Errorf("receipt %q requires an explicit split", id)
			}
			continue
		}
		if len(attached) < 2 || r.Amount == "" || !currencies.Known(r.Currency) {
			return fmt.Errorf("split receipt %q requires at least two postings and an exact total", id)
		}
		rest, cancelled := costAmount(r.Amount), new(big.Rat)
		for _, p := range attached {
			switch {
			case l.reversed[p.ID]:
				if r.counts(p) {
					cancelled.Add(cancelled, costAmount(p.Amount))
				}
			case !r.counts(p):
				return fmt.Errorf("split receipt %q has an invalid share %q", id, p.ID)
			default:
				rest.Sub(rest, costAmount(p.Amount))
			}
		}
		// Only a cancelled share leaves a part of the receipt open.
		if rest.Sign() < 0 || rest.Cmp(cancelled) > 0 {
			return fmt.Errorf("split receipt %q shares do not equal its amount", id)
		}
	}
	return nil
}

// counts reports whether a posting can be a share of the receipt.
func (r CostReceipt) counts(p CostPosting) bool {
	return p.State == CostBooked && p.Currency == r.Currency
}

// openRest is what the live shares of a split receipt leave of its amount.
func (l Ledger) openRest(r CostReceipt) (rest *big.Rat, shares int) {
	rest = costAmount(r.Amount)
	for _, p := range l.postings {
		if !l.reversed[p.ID] && slices.Contains(p.ReceiptIDs, r.ID) && r.counts(p) {
			rest.Sub(rest, costAmount(p.Amount))
			shares++
		}
	}
	return rest, shares
}

// CheckSplits refuses entries about to be saved that leave a part of a split
// receipt open without cancelling a share of it. An entry that splits the
// receipt states all of its shares.
func (p Projection) CheckSplits(before Projection, added []Operation) error {
	split := map[string]Operation{}
	for _, op := range added {
		if c := p.journal.effects[op.ID].Cost; c != nil && c.Receipt != nil {
			split[c.Receipt.ID] = op
		}
	}
	for _, r := range p.Costs.Receipts() {
		if !r.Split {
			continue
		}
		rest, shares := p.Costs.openRest(r)
		if op, ok := split[r.ID]; ok {
			if rest.Sign() != 0 || shares < 2 {
				return contradiction(fmt.Errorf("split receipt %q needs at least two shares that equal its amount", r.ID), op.entry())
			}
			continue
		}
		allowed, _ := before.Costs.openRest(r)
		for _, share := range before.Costs.postings {
			if p.Costs.reversed[share.ID] && !before.Costs.reversed[share.ID] && slices.Contains(share.ReceiptIDs, r.ID) && r.counts(share) {
				allowed.Add(allowed, costAmount(share.Amount))
			}
		}
		if rest.Cmp(allowed) > 0 {
			return fmt.Errorf("split receipt %q shares do not equal its amount", r.ID)
		}
	}
	return nil
}

// Receipts includes documents whose bookings were reversed or whose services
// were deleted. No ledger operation deletes a file.
func (l Ledger) Receipts() []CostReceipt {
	out := make([]CostReceipt, 0, len(l.receipts))
	for _, id := range slices.Sorted(maps.Keys(l.receipts)) {
		out = append(out, l.receipts[id])
	}
	return out
}

// CorrectCostPosting retains the stable payer and evidence through a correction.
func CorrectCostPosting(original, replacement CostPosting) (CostPosting, error) {
	if original.ID == "" || original.ID != replacement.ID {
		return CostPosting{}, fmt.Errorf("posting correction requires the original ID")
	}
	original, err := normalizePosting(original)
	if err != nil {
		return CostPosting{}, err
	}
	if original.PayerGearID != "" || original.Storage {
		replacement.PayerGearID, replacement.Storage = original.PayerGearID, original.Storage
	}
	replacement.ReceiptIDs = unionIDs(original.ReceiptIDs, replacement.ReceiptIDs)
	replacement.SourceIDs = unionIDs(original.SourceIDs, replacement.SourceIDs)
	return normalizePosting(replacement)
}

type CostCancellation string

const (
	KeepCost    CostCancellation = "keep"
	ReverseCost CostCancellation = "reverse"
)

func cloneCostPosting(p CostPosting) CostPosting {
	p.ReceiptIDs = slices.Clone(p.ReceiptIDs)
	p.SourceIDs = slices.Clone(p.SourceIDs)
	return p
}
