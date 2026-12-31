package workshop

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

// LegacyReport is the immutable takeover record. Evidence retains even those
// rows that cannot safely become mounts, statuses or balances.
type LegacyReport struct {
	Takeover
	Before         LegacyTotals    `json:"before"`
	After          LegacyTotals    `json:"after"`
	Reconciliation []LegacyReading `json:"reconciliation"`
	// Templates lists the layouts the takeover inferred for legacy entries.
	Templates []LegacyTemplate `json:"templates,omitempty"`
	// Positions counts the parts at takeover in an inferred layout that
	// received their position, and those left for review.
	Positions LegacyPositions `json:"positions,omitzero"`
	// rotationParts holds the proven windows of legacy rotation members,
	// rotated the members per reconstructed group and placed the parts that
	// Positions counts as placed; they serve the takeover that builds the
	// report and are not stored.
	rotationParts map[string]*legacyRotationWindow
	rotated       map[string][]string
	placed        map[string]bool
}

type LegacyEvidence struct {
	Services  LegacyServices   `json:"services,omitzero"`
	Items     []LegacyItem     `json:"items"`
	Locations []LegacyLocation `json:"locations"`
	Swaps     []LegacySwap     `json:"swaps"`
	Rotations []LegacyRotation `json:"rotations"`
	Members   []LegacyMember   `json:"members"`
	Costs     []LegacyCost     `json:"costs"`
	// Fills names the parts whose type was a fill in the account catalog
	// at takeover. A fill cannot leave its assembly, so its dated
	// location lies inside its current parent.
	Fills []string `json:"fills,omitempty"`
	// Currencies lists every currency the account stated anywhere: on its
	// gear, whose currency also covered the parts and services listed there,
	// and on its documents.
	Currencies []string `json:"currencies,omitempty"`
	// OpenLegs lists the multisport activities with a leg that has no gear
	// although another leg of the same sport has. Whether the whole stood for
	// that leg is unknown. Only the takeover itself needs it, so the stored
	// evidence does not name these activities.
	OpenLegs []string `json:"-"`
}

type LegacyItem struct {
	Target      Target              `json:"target"`
	Number      int64               `json:"number,omitempty"`
	GearID      string              `json:"gearId,omitempty"`
	ParentID    string              `json:"parentId,omitempty"`
	Slot        string              `json:"slot,omitempty"`
	State       string              `json:"state"`
	Retired     *bool               `json:"retired"`
	Review      string              `json:"review"`
	InstalledAt time.Time           `json:"installedAt,omitzero"`
	RemovedAt   time.Time           `json:"removedAt,omitzero"`
	RetiredAt   time.Time           `json:"retiredAt,omitzero"`
	Values      map[Metric]*float64 `json:"values"`
}

type LegacyLocation struct {
	ID     string              `json:"id"`
	PartID string              `json:"partId"`
	GearID string              `json:"gearId"`
	Start  time.Time           `json:"start"`
	End    time.Time           `json:"end,omitzero"`
	Values map[Metric]*float64 `json:"values"`
}

type LegacySwap struct {
	ID        string    `json:"id"`
	GearID    string    `json:"gearId"`
	OldPartID string    `json:"oldPartId,omitempty"`
	NewPartID string    `json:"newPartId,omitempty"`
	Slot      string    `json:"slot"`
	At        time.Time `json:"at"`
}

type LegacyRotation struct {
	ID         string   `json:"id"`
	GearID     string   `json:"gearId"`
	Name       string   `json:"name"`
	IntervalKM *float64 `json:"intervalKm"`
	IntervalHM *float64 `json:"intervalHm"`
	Metric     Metric   `json:"metric,omitempty"`
	Interval   *float64 `json:"interval"`
}

type LegacyMember struct {
	ID            string              `json:"id"`
	GroupID       string              `json:"groupId"`
	PartID        string              `json:"partId"`
	Position      int                 `json:"position"`
	Active        *bool               `json:"active"`
	LastSwappedAt time.Time           `json:"lastSwappedAt,omitzero"`
	Values        map[Metric]*float64 `json:"values"`
}

// Amounts are raw evidence in hundredths, not ledger postings. An invoice
// can document a purchase already in the inventory.
type LegacyCost struct {
	Record     LegacyReference `json:"record"`
	GearID     string          `json:"gearId,omitempty"`
	PartID     string          `json:"partId,omitempty"`
	ServiceID  string          `json:"serviceId,omitempty"`
	Currency   string          `json:"currency,omitempty"`
	Hundredths int64           `json:"hundredths"`
	Date       string          `json:"date,omitempty"`
	// Storage marks a part purchase booked as stock. Source rows never set
	// it; ApplyLegacyCostDefaults does for a part never at any gear.
	Storage bool `json:"-" db:"-"`
}

// LegacyCostDefault completes a legacy amount from other evidence of the
// same account. The source row stays unchanged in the evidence. Basis
// names the evidence: "account" for the only currency the account ever
// used, "gear" for the only gear a part was ever recorded at, "stock" for
// a part never recorded at any gear.
type LegacyCostDefault struct {
	Record        LegacyReference `json:"record"`
	Currency      string          `json:"currency,omitempty"`
	PayerGearID   string          `json:"payerGearId,omitempty"`
	Storage       bool            `json:"storage,omitempty"`
	CurrencyBasis string          `json:"currencyBasis,omitempty"`
	PayerBasis    string          `json:"payerBasis,omitempty"`
}

// Apply returns the rows completed by the defaults recorded at takeover.
func ApplyLegacyCostDefaults(rows []LegacyCost, defaults []LegacyCostDefault) []LegacyCost {
	if len(defaults) == 0 {
		return rows
	}
	byRecord := make(map[LegacyReference]LegacyCostDefault, len(defaults))
	for _, d := range defaults {
		byRecord[d.Record] = d
	}
	out := slices.Clone(rows)
	for i, row := range out {
		d, ok := byRecord[row.Record]
		if !ok {
			continue
		}
		if row.Currency == "" {
			out[i].Currency = d.Currency
		}
		if row.GearID == "" && !row.Storage {
			out[i].GearID, out[i].Storage = d.PayerGearID, d.Storage
		}
	}
	return out
}

type LegacyTotals struct {
	Gear                int                `json:"gear"`
	Parts               int                `json:"parts"`
	Assignments         int                `json:"assignments"`
	ActivityAssignments int                `json:"activityAssignments"`
	Swaps               int                `json:"swaps"`
	Rotations           int                `json:"rotations"`
	Members             int                `json:"members"`
	Costs               int                `json:"costs"`
	UnknownCurrency     int                `json:"unknownCurrency"`
	Amounts             map[string]int64   `json:"amounts"`
	GearUsage           map[Metric]float64 `json:"gearUsage"`
	PartUsage           map[Metric]float64 `json:"partUsage"`
}

// Empty reports totals of an account without any equipment data.
func (t LegacyTotals) Empty() bool {
	return t.Gear+t.Parts+t.Assignments+t.ActivityAssignments+t.Swaps+t.Rotations+t.Members+t.Costs == 0
}

type LegacyStatus struct {
	Target Target    `json:"target"`
	At     time.Time `json:"at"`
	Order  int64     `json:"order"`
	State  string    `json:"state"`
	Source string    `json:"source"`
	// Reserve marks a rotation member that the swaps prove is not mounted.
	Reserve bool `json:"reserve,omitempty"`
}

// legacyUndated is the source of a status whose start the records do not
// tell. It holds from the takeover on at the latest.
const legacyUndated = "takeover"

type LegacyOpening struct {
	Metric Metric `json:"metric"`
	Opening
}

type LegacyConflict struct {
	Target Target          `json:"target"`
	Record LegacyReference `json:"record"`
	Code   string          `json:"code"`
	Source string          `json:"source"`
	Metric Metric          `json:"metric,omitempty"`
	// Subject, Action and Rotation are derived when a point is shown (see
	// Described); the stored takeover leaves them out.
	Subject  string               `json:"subject,omitempty"`
	Action   string               `json:"action,omitempty"`
	Rotation *LegacyPointRotation `json:"rotation,omitempty"`
}

type LegacyReading struct {
	Target    Target   `json:"target"`
	Metric    Metric   `json:"metric"`
	Stored    *float64 `json:"stored"`
	Recorded  float64  `json:"recorded"`
	Missing   int      `json:"missing"`
	Conflicts int      `json:"conflicts"`
	Result    *float64 `json:"result"`
	Source    string   `json:"source"`
}

// ErrLegacyUnbalanced marks legacy data that cannot be reconciled with the
// dated history without losing or inventing values. Every
// *LegacyReconcileError matches it. Other errors are not caused by the data.
var ErrLegacyUnbalanced = errors.New("legacy data does not reconcile")

// Reconciliation failure codes.
const (
	LegacyInvalidIdentity      = "invalid_identity"
	LegacyUnresolvedAssignment = "unresolved_assignment"
	LegacyBalanceLoss          = "balance_loss"
	LegacyCostOverflow         = "cost_overflow"
	LegacySourceTotals         = "source_totals"
)

// LegacyReconcileError names the reason the legacy data does not balance
// and, where one row causes it, the gear or part of that row.
type LegacyReconcileError struct {
	Code   string
	Metric Metric
	Target Target
}

func (e *LegacyReconcileError) Error() string {
	if e.Metric != "" {
		return fmt.Sprintf("legacy data does not reconcile: %s (%s)", e.Code, e.Metric)
	}
	return "legacy data does not reconcile: " + e.Code
}

func (e *LegacyReconcileError) Is(target error) bool { return target == ErrLegacyUnbalanced }

// LegacyInvalidTotal is the review point of a stored total that is no
// valid count, e.g. a negative distance. The takeover treats it as unknown
// and asks for the current counter reading instead (see LegacyReview).
const LegacyInvalidTotal = "invalid_total"

func unbalanced(code string, m Metric) error { return &LegacyReconcileError{Code: code, Metric: m} }

func unbalancedAt(code string, m Metric, t Target) error {
	return &LegacyReconcileError{Code: code, Metric: m, Target: t}
}

func (item LegacyItem) ref() LegacyReference {
	if item.Target.Kind == GearTarget {
		return LegacyReference{GearTarget, item.Target.ID}
	}
	return LegacyReference{legacyComponent, item.Target.ID}
}

func (r *LegacyReport) conflict(t Target, ref LegacyReference, code string) {
	if c := (LegacyConflict{Target: t, Record: ref, Code: code, Source: ref.Kind}); !slices.Contains(r.Conflicts, c) {
		r.Conflicts = append(r.Conflicts, c)
	}
}

// ReconcileLegacy consumes a complete account snapshot. Sort by stable source
// IDs so that the report is reproducible regardless of query order.
func ReconcileLegacy(at time.Time, e LegacyEvidence, rows []Assignment) (LegacyReport, error) {
	if at.IsZero() {
		return LegacyReport{}, fmt.Errorf("missing takeover time")
	}
	// Normalize timestamp offsets without reordering or mutating the caller's rows.
	e.Items = slices.Clone(e.Items)
	e.Locations = slices.Clone(e.Locations)
	e.Swaps = slices.Clone(e.Swaps)
	e.Rotations = slices.Clone(e.Rotations)
	e.Members = slices.Clone(e.Members)
	e.Costs = slices.Clone(e.Costs)
	e.Fills = slices.Compact(slices.Sorted(slices.Values(e.Fills)))
	e.Currencies = slices.Compact(slices.Sorted(slices.Values(e.Currencies)))
	for i, item := range e.Items {
		e.Items[i].InstalledAt = item.InstalledAt.UTC()
		e.Items[i].RemovedAt = item.RemovedAt.UTC()
		e.Items[i].RetiredAt = item.RetiredAt.UTC()
	}
	for i, l := range e.Locations {
		e.Locations[i].Start = l.Start.UTC()
		e.Locations[i].End = l.End.UTC()
	}
	for i, s := range e.Swaps {
		e.Swaps[i].At = s.At.UTC()
	}
	for i, m := range e.Members {
		e.Members[i].LastSwappedAt = m.LastSwappedAt.UTC()
	}
	slices.SortFunc(e.Items, func(a, b LegacyItem) int {
		return compareTargets(a.Target, b.Target)
	})
	slices.SortFunc(e.Locations, func(a, b LegacyLocation) int { return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(e.Swaps, func(a, b LegacySwap) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(e.Rotations, func(a, b LegacyRotation) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(e.Members, func(a, b LegacyMember) int {
		return cmp.Or(cmp.Compare(a.GroupID, b.GroupID), cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
	})
	slices.SortFunc(e.Costs, func(a, b LegacyCost) int {
		return cmp.Or(cmp.Compare(a.Record.Kind, b.Record.Kind), cmp.Compare(a.Record.ID, b.Record.ID))
	})
	r := LegacyReport{At: at.UTC(), Evidence: e, Baseline: []Change{}, Openings: []LegacyOpening{}, Statuses: []LegacyStatus{}, Conflicts: []LegacyConflict{}, Reconciliation: []LegacyReading{}}
	items := make(map[Target]LegacyItem, len(e.Items))
	for _, item := range e.Items {
		if _, ok := items[item.Target]; ok || !item.Target.valid() {
			if item.Target.ID == "" {
				return LegacyReport{}, unbalanced(LegacyInvalidIdentity, "")
			}
			return LegacyReport{}, unbalancedAt(LegacyInvalidIdentity, "", item.Target)
		}
		items[item.Target] = item
	}
	for _, row := range rows {
		if _, ok := items[Target{GearTarget, row.GearID}]; !ok {
			return LegacyReport{}, unbalancedAt(LegacyUnresolvedAssignment, "", Target{GearTarget, row.GearID})
		}
	}
	if err := r.project(items); err != nil {
		return LegacyReport{}, err
	}
	inactive := map[string]time.Time{}
	for _, s := range r.Statuses {
		if s.Target.Kind == GearTarget && s.State != "active" {
			inactive[s.Target.ID] = s.At
		}
	}
	conflicted := map[string]bool{}
	for _, row := range rows {
		if start, ok := inactive[row.GearID]; ok && !row.StartedAt.Before(start) && !row.IsGroupSecondary {
			conflicted[row.GearID] = true
		}
	}
	for _, item := range e.Items {
		if item.Target.Kind == GearTarget && conflicted[item.Target.ID] {
			r.conflict(item.Target, item.ref(), "activity_status_conflict")
		}
	}
	timeline, err := BuildTimeline(r.Baseline)
	if err != nil {
		return LegacyReport{}, err
	}
	// The commit replays the same statuses and mounts.
	if _, err = BuildLifecycle(timeline, r.statusChanges()); err != nil {
		return LegacyReport{}, err
	}
	r.checkRotations(timeline)
	r.resolveCosts(items)
	uses, err := ResolveUsage(rows, timeline.Effective)
	if err != nil {
		return LegacyReport{}, err
	}
	history := legacyUsage{index: NewUsageIndex(uses, time.UTC)}
	if apart := separateActivities(rows, e.OpenLegs); apart != nil {
		uses, err := ResolveUsage(apart, timeline.Effective)
		if err != nil {
			return LegacyReport{}, err
		}
		history.apart = new(NewUsageIndex(uses, time.UTC))
	}
	if err = r.reconcileBalances(history, len(rows)); err != nil {
		return LegacyReport{}, err
	}
	return r, nil
}

// legacyUsage holds the dated history as it counts now and, if the account has
// multisport activities, as the stored totals counted it before.
type legacyUsage struct {
	index UsageIndex
	// apart counts a multisport activity and each of its legs on its own.
	apart *UsageIndex
}

// separateActivities returns the assignments without the link between a leg and
// its multisport activity, or nil if there is no such link. The legs of open
// activities stay linked, so that no total which needs them is explained.
func separateActivities(rows []Assignment, open []string) []Assignment {
	var openParents map[string]bool
	if len(open) > 0 {
		openParents = make(map[string]bool, len(open))
		for _, parent := range open {
			openParents[parent] = true
		}
	}
	var apart []Assignment
	for i, row := range rows {
		if row.ParentID == "" || openParents[row.ParentID] {
			continue
		}
		if apart == nil {
			apart = slices.Clone(rows)
		}
		apart[i].ParentID = ""
	}
	return apart
}

// legacyItemCounters reuses the item's dated totals and loads the older totals
// only when a stored reading might have counted the same activity twice.
type legacyItemCounters struct {
	counted, apart map[Metric]Counter
}

// doubleCount returns the part of an item's stored total that counted a use
// twice, and its source for the reading. The stored total must equal what the
// earlier rules make of the same activities.
func (r *LegacyReport) doubleCount(history legacyUsage, item LegacyItem, metric Metric, stored float64, counters *legacyItemCounters) (float64, string, error) {
	c := counters.counted[metric]
	if history.apart != nil && c.Complete && stored > c.Value && !sameLegacyTotal(stored, c.Value) {
		if counters.apart == nil {
			apart, err := history.apart.Counters(CounterQuery{Target: item.Target, Mode: Lifetime, End: r.At})
			if err != nil {
				return 0, "", err
			}
			counters.apart = apart
		}
		twice := func(m Metric) bool {
			v := item.Values[m]
			return v != nil && counters.apart[m].Complete && sameLegacyTotal(counters.apart[m].Value, *v) && !sameLegacyTotal(counters.counted[m].Value, *v)
		}
		// A small number such as the uses can agree by chance.
		if twice(metric) && (twice(DistanceM) || twice(MovingTimeS)) {
			return stored - c.Value, "multisport", nil
		}
	}
	double, err := r.rotationDoubleCount(history.index, item.Target, metric, stored, c)
	if err == nil && double == 0 && history.apart != nil {
		double, err = r.rotationDoubleCount(*history.apart, item.Target, metric, stored, c)
	}
	return double, "rotation", err
}

// rotationDoubleCount returns the part of a rotation member's stored total
// that counted the other members' windows: the stored value must equal the
// legacy count over the member's whole time on the gear, and the dated
// windows must be complete.
func (r *LegacyReport) rotationDoubleCount(index UsageIndex, target Target, metric Metric, stored float64, c Counter) (float64, error) {
	w := r.rotationParts[target.ID]
	if target.Kind != PartTarget || w == nil || !w.complete || !w.counted || !c.Complete || stored <= c.Value || sameLegacyTotal(stored, c.Value) {
		return 0, nil
	}
	full, err := index.Counters(CounterQuery{Target: Target{GearTarget, w.gear}, Mode: Period, Start: w.legacyStart, End: w.legacyEnd})
	if err != nil {
		return 0, err
	}
	if g := full[metric]; !g.Complete || !sameLegacyTotal(g.Value, stored) {
		return 0, nil
	}
	return stored - c.Value, nil
}

// sameLegacyUses reports whether the item's stored totals cover exactly the
// uses of the dated history.
func (r *LegacyReport) sameLegacyUses(history legacyUsage, item LegacyItem, counters *legacyItemCounters) (bool, error) {
	stored := item.Values[Uses]
	if stored == nil || !validBalance(Uses, *stored) {
		return false, nil
	}
	if sameLegacyTotal(*stored, counters.counted[Uses].Value) {
		return true, nil
	}
	double, _, err := r.doubleCount(history, item, Uses, *stored, counters)
	return double > 0, err
}

// sameLegacyTotal compares a stored legacy total with one recomputed from
// activities. Both are sums of the same floating-point values in different
// orders, so they may differ in the last bits without any missing ride.
func sameLegacyTotal(stored, recomputed float64) bool {
	return math.Abs(stored-recomputed) <= 1e-6*max(1, math.Abs(stored))
}

func (r *LegacyReport) checkRotations(t Timeline) {
	mounted := map[string]string{}
	for _, span := range t.Effective {
		if span.End.IsZero() {
			mounted[span.PartID] = span.GearID
		}
	}
	groups := r.Evidence.rotationGroups()
	active := map[string]int{}
	for _, g := range groups {
		for _, m := range g.members {
			if m.Active != nil && *m.Active {
				active[g.ID]++
			}
			if m.PartID == "" || g.GearID == "" || m.Active == nil || *m.Active != (mounted[m.PartID] == g.GearID) || m.misplaced || m.LastSwappedAt.After(r.At) {
				r.conflict(Target{GearTarget, g.GearID}, LegacyReference{legacyRotationMember, m.ID}, "rotation_conflict")
			}
		}
	}
	for _, g := range groups {
		if active[g.ID] != 1 {
			r.conflict(Target{GearTarget, g.GearID}, LegacyReference{legacyRotationGroup, g.ID}, "rotation_conflict")
		}
	}
}

func legacyAmounts(counts LegacyTotals, costs []LegacyCost) (LegacyTotals, error) {
	counts.Amounts = map[string]int64{}
	for _, cost := range costs {
		if cost.Currency == "" {
			counts.UnknownCurrency++
			continue
		}
		sum := counts.Amounts[cost.Currency]
		if (cost.Hundredths > 0 && sum > math.MaxInt64-cost.Hundredths) || (cost.Hundredths < 0 && sum < math.MinInt64-cost.Hundredths) {
			return counts, unbalanced(LegacyCostOverflow, "")
		}
		counts.Amounts[cost.Currency] = sum + cost.Hundredths
	}
	return counts, nil
}

// resolveCosts completes legacy amounts from evidence of the same account
// only. A currency follows when the account never used another one. A part
// purchase or service is paid by the only gear the part was ever recorded
// at, or by stock for a part never recorded at any gear. Documents stay
// evidence awaiting review.
func (r *LegacyReport) resolveCosts(items map[Target]LegacyItem) {
	gears := map[string]map[string]bool{}
	at := func(part, gear string) {
		if part == "" {
			return
		}
		if gears[part] == nil {
			gears[part] = map[string]bool{}
		}
		if gear != "" {
			gears[part][gear] = true
		}
	}
	for _, item := range r.Evidence.Items {
		if item.Target.Kind == PartTarget {
			at(item.Target.ID, item.GearID)
		}
	}
	for _, l := range r.Evidence.Locations {
		at(l.PartID, l.GearID)
	}
	for _, s := range r.Evidence.Swaps {
		at(s.OldPartID, s.GearID)
		at(s.NewPartID, s.GearID)
	}
	currency := ""
	if len(r.Evidence.Currencies) == 1 && currencies.Known(r.Evidence.Currencies[0]) {
		currency = r.Evidence.Currencies[0]
	}
	for _, cost := range r.Evidence.Costs {
		if cost.Record.Kind == legacyDocument {
			continue
		}
		d := LegacyCostDefault{Record: cost.Record}
		if cost.Currency == "" && currency != "" {
			d.Currency, d.CurrencyBasis = currency, "account"
		}
		if cost.GearID == "" && cost.PartID != "" {
			if _, known := items[Target{PartTarget, cost.PartID}]; known {
				switch seen := gears[cost.PartID]; len(seen) {
				case 0:
					d.Storage, d.PayerBasis = true, "stock"
				case 1:
					for id := range seen {
						if items[Target{GearTarget, id}].confirmed() {
							d.PayerGearID, d.PayerBasis = id, "gear"
						}
					}
				}
			}
		}
		if d.CurrencyBasis != "" || d.PayerBasis != "" {
			r.CostDefaults = append(r.CostDefaults, d)
		}
	}
}

func (r *LegacyReport) reconcileBalances(history legacyUsage, assignments int) error {
	e := r.Evidence
	counts := LegacyTotals{Assignments: len(e.Locations), ActivityAssignments: assignments, Swaps: len(e.Swaps), Rotations: len(e.Rotations), Members: len(e.Members), Costs: len(e.Costs)}
	before, err := legacyAmounts(counts, e.Costs)
	if err != nil {
		return err
	}
	resolved := ApplyLegacyCostDefaults(e.Costs, r.CostDefaults)
	after, err := legacyAmounts(counts, resolved)
	if err != nil {
		return err
	}
	// One review point per cause, so that the causes can be grouped.
	for _, cost := range resolved {
		target := Target{GearTarget, cost.GearID}
		if cost.PartID != "" {
			target = Target{PartTarget, cost.PartID}
		}
		switch {
		case cost.Record.Kind == legacyDocument:
			r.conflict(target, cost.Record, "cost_review")
			continue
		case cost.Currency == "":
			r.conflict(target, cost.Record, "cost_currency")
		}
		if cost.Date == "" {
			r.conflict(target, cost.Record, "cost_date")
		}
	}
	r.Before, r.After = before, after
	r.Before.PartUsage, r.After.PartUsage = map[Metric]float64{}, map[Metric]float64{}
	r.Before.GearUsage, r.After.GearUsage = map[Metric]float64{}, map[Metric]float64{}
	// Legacy totals of a rotation member counted every activity on its gear
	// since mounting, including those of the other members. Where the swaps
	// date every window, that double count is explained, and so are a
	// multisport activity counted next to its legs and time counted by an
	// earlier rule.
	explained := map[string]map[Metric]float64{GearTarget: {}, PartTarget: {}}
	// Before keeps every stored total, as the source sums do. Only the valid
	// ones must reappear after the takeover; an invalid one stays unknown.
	valid := map[string]map[Metric]float64{GearTarget: {}, PartTarget: {}}
	for _, item := range e.Items {
		credit := explained[item.Target.Kind]
		before, after, known := r.Before.PartUsage, r.After.PartUsage, valid[PartTarget]
		if item.Target.Kind == GearTarget {
			r.Before.Gear++
			r.After.Gear++
			before, after, known = r.Before.GearUsage, r.After.GearUsage, valid[GearTarget]
		} else {
			r.Before.Parts++
			r.After.Parts++
		}
		counters, err := history.index.Counters(CounterQuery{Target: item.Target, Mode: Lifetime, End: r.At})
		if err != nil {
			return err
		}
		itemCounters := legacyItemCounters{counted: counters}
		sameUses, err := r.sameLegacyUses(history, item, &itemCounters)
		if err != nil {
			return err
		}
		for _, metric := range usageMetrics {
			c := counters[metric]
			stored := item.Values[metric]
			reading := LegacyReading{Target: item.Target, Metric: metric, Stored: stored, Recorded: c.Value, Missing: c.After.Missing, Conflicts: c.After.Conflicts, Source: "activities"}
			if c.Value > 0 || counters[Uses].Value > 0 && c.After.Missing == 0 && !c.Conflict {
				reading.Result = new(c.Value)
			}
			if stored != nil {
				before[metric] += *stored
			}
			if stored != nil && !validBalance(metric, *stored) {
				// No count can be negative, fractional or beyond exact
				// range. The usage recorded with the entry still counts,
				// like for an entry without a stored total; the user records
				// the current reading as its opening balance.
				reading.Source = "invalid"
				r.Conflicts = append(r.Conflicts, LegacyConflict{Target: item.Target, Record: item.ref(), Code: LegacyInvalidTotal, Source: item.ref().Kind, Metric: metric})
				stored = nil
			} else if stored != nil {
				known[metric] += *stored
				reading.Result = stored
				double, source, err := r.doubleCount(history, item, metric, *stored, &itemCounters)
				if err != nil {
					return err
				}
				if double > 0 {
					credit[metric] += double
					reading.Result, reading.Source = new(c.Value), source
				} else if metric == ElapsedTimeS && sameUses && !sameLegacyTotal(*stored, c.Value) {
					// The same rides, but their time was summed when it still
					// included pauses. That is no usage without a ride.
					credit[metric] += max(0, *stored-c.Value)
					reading.Result, reading.Source = new(c.Value), "time"
				} else if !sameLegacyTotal(*stored, c.Value) || !c.Complete {
					reading.Source = "opening"
					r.Openings = append(r.Openings, LegacyOpening{Metric: metric, Target: item.Target, Value: *stored, At: r.At, Source: item.ref().Kind, Estimated: true})
				}
			} else if reading.Result == nil {
				reading.Source = "unknown"
			}
			if c.Conflict || stored != nil && reading.Source != "time" && c.Value > *stored && !sameLegacyTotal(*stored, c.Value) {
				r.Conflicts = append(r.Conflicts, LegacyConflict{Target: item.Target, Record: item.ref(), Code: "balance_conflict", Source: item.ref().Kind, Metric: metric})
			}
			if reading.Result != nil {
				after[metric] += *reading.Result
			}
			// Both sides add the same values in another grouping and may
			// differ in the last bits.
			kept := after[metric] + credit[metric]
			if math.IsInf(before[metric], 0) || !validAmount(known[metric]) || !validAmount(after[metric]) || kept < known[metric] && !sameLegacyTotal(known[metric], kept) {
				return unbalancedAt(LegacyBalanceLoss, metric, item.Target)
			}
			r.Reconciliation = append(r.Reconciliation, reading)
		}
	}
	return nil
}
