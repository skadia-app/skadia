package workshop

import (
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

// CostQuery uses the same half-open interval for bookings and activity starts.
// A zero target requests account-wide totals. Gear selects the original payer
// and part selects the subject, including postings paid at another location.
// RelatedParts adds purchase evidence alongside a gear result.
type CostQuery struct {
	Target       Target
	Start, End   time.Time
	Openings     map[Metric]Opening
	Gaps         map[Metric]bool
	RelatedParts []string
	// lifetime marks a cost-to-date report of one item. It has no start,
	// so an undated charge of the item still belongs to it.
	lifetime bool
}

type CostIssueCode string

const (
	CostIssueAmbiguousPosting CostIssueCode = "ambiguousPosting"
	CostIssueAmbiguousReceipt CostIssueCode = "ambiguousReceipt"
	CostIssueUnknownPrice     CostIssueCode = "unknownPrice"
	CostIssueUnknownCurrency  CostIssueCode = "unknownCurrency"
	CostIssueUnknownDate      CostIssueCode = "unknownDate"
	CostIssueUnknownPayer     CostIssueCode = "unknownPayer"
)

type CostIssue struct {
	Code      CostIssueCode `json:"code"`
	PostingID string        `json:"postingId,omitempty"`
	ReceiptID string        `json:"receiptId,omitempty"`
}

type CurrencyCost struct {
	Currency      string  `json:"currency"`
	Amount        string  `json:"amount"`
	Complete      bool    `json:"complete"`
	PerKm         *string `json:"perKm"`
	PerMovingHour *string `json:"perMovingHour"`
}

// Undated lists the charges a bounded report cannot place in its period.
// They are shown for review apart from Postings and never affect Totals.
type CostReport struct {
	incomplete       map[string]map[CostIssueCode]int
	Totals           []CurrencyCost `json:"totals"`
	Postings         []CostPosting  `json:"postings"`
	Undated          []CostPosting  `json:"undated"`
	RelatedPurchases []CostPosting  `json:"relatedPurchases"`
	Issues           []CostIssue    `json:"issues"`
}

// Costs sums only known charges in each currency. A bounded report lists
// undated charges separately and excludes them from its totals. A metric
// without a complete positive denominator cannot produce a ratio.
func (l Ledger) Costs(q CostQuery, usages UsageIndex) (CostReport, error) {
	if q.Target != (Target{}) && !q.Target.valid() {
		return CostReport{}, fmt.Errorf("invalid cost target")
	}
	if !q.End.IsZero() && q.End.Before(q.Start) {
		return CostReport{}, fmt.Errorf("invalid cost interval")
	}
	if len(q.RelatedParts) != 0 && q.Target.Kind != GearTarget {
		return CostReport{}, fmt.Errorf("related purchase selection requires gear")
	}
	mode := Period
	if q.Start.IsZero() && q.End.IsZero() {
		mode = Lifetime
	}
	var counters map[Metric]Counter
	if q.Target != (Target{}) {
		var err error
		counters, err = usages.Counters(CounterQuery{
			Target: q.Target, Mode: mode, Start: q.Start, End: q.End, Gaps: q.Gaps, Openings: q.Openings,
		})
		if err != nil {
			return CostReport{}, err
		}
	}
	return l.costReport(q, counters), nil
}

func (l Ledger) costReport(q CostQuery, counters map[Metric]Counter) CostReport {
	out := CostReport{
		Totals: []CurrencyCost{}, Postings: []CostPosting{}, Undated: []CostPosting{}, RelatedPurchases: []CostPosting{}, Issues: []CostIssue{},
	}
	amounts := make(map[string]*big.Rat)
	block := func(currency string, code CostIssueCode) {
		key := currencyKey(currency)
		if out.incomplete == nil {
			out.incomplete = make(map[string]map[CostIssueCode]int)
		}
		if out.incomplete[key] == nil {
			out.incomplete[key] = map[CostIssueCode]int{}
		}
		out.incomplete[key][code]++
	}
	reviewReceipts := make(map[string]bool)
	related := make(map[string]bool, len(q.RelatedParts))
	for _, id := range q.RelatedParts {
		related[id] = true
	}

	addIssue := func(p CostPosting, code CostIssueCode, blocksTotal bool) {
		out.Issues = append(out.Issues, CostIssue{PostingID: p.ID, Code: code})
		if blocksTotal {
			block(p.Currency, code)
		}
	}

	bounded := (!q.Start.IsZero() || !q.End.IsZero()) && !q.lifetime
	postings := l.postings
	if q.Target != (Target{}) && len(related) == 0 {
		postings = l.byTarget[q.Target]
	}
	for _, p := range postings {
		if l.reversed[p.ID] || (!p.At.IsZero() && !Window{q.Start, q.End}.Contains(p.At)) {
			continue
		}
		if related[p.Target.ID] && p.Target.Kind == PartTarget && p.Kind == CostPurchase {
			out.RelatedPurchases = append(out.RelatedPurchases, cloneCostPosting(p))
		}
		if !costTargetMatches(p, q.Target) {
			continue
		}
		// An undated charge belongs to no period: listed for review, it
		// neither enters nor qualifies a bounded total, whatever its state.
		if bounded && p.At.IsZero() {
			out.Undated = append(out.Undated, cloneCostPosting(p))
			if p.State != CostIncluded {
				addIssue(p, CostIssueUnknownDate, false)
			}
			continue
		}
		out.Postings = append(out.Postings, cloneCostPosting(p))
		for _, id := range p.ReceiptIDs {
			if l.receipts[id].Ambiguous {
				reviewReceipts[id] = true
			}
		}

		switch p.State {
		case CostIncluded:
			continue
		case CostUnknownPrice:
			addIssue(p, CostIssueUnknownPrice, true)
		case CostAmbiguous:
			addIssue(p, CostIssueAmbiguousPosting, true)
		}
		if p.At.IsZero() {
			addIssue(p, CostIssueUnknownDate, false)
		}
		if p.PayerGearID == "" && !p.Storage {
			addIssue(p, CostIssueUnknownPayer, false)
		}
		known := currencies.Known(p.Currency)
		if !known && p.Amount != "" {
			addIssue(p, CostIssueUnknownCurrency, true)
		}
		if p.State != CostBooked || !known {
			continue
		}
		if amounts[p.Currency] == nil {
			amounts[p.Currency] = new(big.Rat)
		}
		amounts[p.Currency].Add(amounts[p.Currency], costAmount(p.Amount))
	}

	if q.Target == (Target{}) {
		for id, receipt := range l.receipts {
			if receipt.Ambiguous {
				reviewReceipts[id] = true
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(reviewReceipts)) {
		out.Issues = append(out.Issues, CostIssue{ReceiptID: id, Code: CostIssueAmbiguousReceipt})
		block(l.receipts[id].Currency, CostIssueAmbiguousReceipt)
	}

	for _, code := range slices.Sorted(maps.Keys(amounts)) {
		amount := amounts[code]
		total := CurrencyCost{Currency: code, Amount: costDecimal(amount, 18), Complete: out.incomplete[""] == nil && out.incomplete[code] == nil}
		if total.Complete {
			total.PerKm = costRate(amount, counters[DistanceM], 1000)
			total.PerMovingHour = costRate(amount, counters[MovingTimeS], 3600)
		}
		out.Totals = append(out.Totals, total)
	}
	return out
}

// IncompleteReasons counts the issues that prevented a complete sum.
// Issues without a known currency affect every displayed total.
func (r CostReport) IncompleteReasons(currency string) map[CostIssueCode]int {
	counts := map[CostIssueCode]int{}
	maps.Copy(counts, r.incomplete[""])
	if currency != "" {
		for code, n := range r.incomplete[currency] {
			counts[code] += n
		}
	}
	return counts
}

// IncompleteCurrencies also includes currencies without a single known price.
// Leave their sums absent, even when another currency has a known total.
func (r CostReport) IncompleteCurrencies() map[string]map[CostIssueCode]int {
	out := map[string]map[CostIssueCode]int{}
	for code := range r.incomplete {
		if code != "" {
			out[code] = r.IncompleteReasons(code)
		}
	}
	for _, total := range r.Totals {
		if !total.Complete && out[total.Currency] == nil {
			out[total.Currency] = r.IncompleteReasons(total.Currency)
		}
	}
	return out
}

// currencyKey files every unknown currency under the empty code.
func currencyKey(code string) string {
	if !currencies.Known(code) {
		return ""
	}
	return code
}

func costTargetMatches(p CostPosting, target Target) bool {
	switch target.Kind {
	case GearTarget:
		return target.ID == p.PayerGearID
	case PartTarget:
		return target == p.Target
	default:
		return true
	}
}

func costRate(amount *big.Rat, counter Counter, units int64) *string {
	if !counter.Complete || counter.Value <= 0 || math.IsNaN(counter.Value) || math.IsInf(counter.Value, 0) {
		return nil
	}
	rate := new(big.Rat).Mul(amount, big.NewRat(units, 1))
	rate.Quo(rate, new(big.Rat).SetFloat64(counter.Value))
	result := costDecimal(rate, 12)
	return &result
}
