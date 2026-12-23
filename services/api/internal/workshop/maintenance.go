package workshop

import (
	"fmt"
	"math/big"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

type DueState string

const (
	Current   DueState = "current"
	DueSoon   DueState = "dueSoon"
	Due       DueState = "due"
	Overdue   DueState = "overdue"
	Unclear   DueState = "unclear"
	Completed DueState = "completed"
)

// MaintenanceTask uses a confirmed start. Calendar conditions and fixed dates
// retain their creation zone even if the account's reporting zone changes.
// catalog.WarningPercent resolves a missing warning.
type MaintenanceTask struct {
	ID             string                 `json:"id"`
	Target         Target                 `json:"target"`
	Start          time.Time              `json:"start"`
	Zone           string                 `json:"zone"`
	OneOff         bool                   `json:"oneOff,omitempty"`
	Date           string                 `json:"date,omitempty"`
	LeadDays       int                    `json:"leadDays,omitempty"`
	WarningPercent *float64               `json:"warningPercent,omitempty"`
	Conditions     []MaintenanceCondition `json:"conditions,omitempty"`
}

type MaintenanceCondition struct {
	Metric Metric  `json:"metric"`
	Limit  float64 `json:"limit"`
	Lead   int     `json:"lead,omitempty"` // Overrides the percentage, in the unit of the limit.
}

// MaintenanceEvidence belongs to one task. Confirmations refer to a
// particular interval start and must be reconfirmed if that boundary changes.
// UnknownStart marks an interval that already ran at its start, for an
// unknown time.
type MaintenanceEvidence struct {
	UnknownStart   bool               `json:"unknownStart,omitempty"`
	Reported       map[Metric]float64 `json:"reported,omitempty"`
	Openings       map[Metric]Opening `json:"openings,omitempty"`
	Confirmed      map[Metric]float64 `json:"confirmed,omitempty"`
	ConfirmedStart time.Time          `json:"confirmedStart,omitzero"`
	// CalendarStart is the instant calendar days count from when it differs
	// from the start of the interval.
	CalendarStart time.Time `json:"calendarStart,omitzero"`
}

type TaskStatus struct {
	ID            string    `json:"id"`
	Target        Target    `json:"target"`
	OneOff        bool      `json:"oneOff"`
	Since         time.Time `json:"since"`
	LastServiceID string    `json:"lastServiceId,omitempty"`
	State         DueState  `json:"state"`
	// Reported is the most urgent reminder of an earlier record that the
	// evidence neither proves nor refutes. It never changes State.
	Reported   DueState          `json:"reported,omitempty"`
	Primary    int               `json:"primary"` // Condition index, or -1 without an interval.
	Conditions []ConditionStatus `json:"conditions,omitempty"`
	DueAt      time.Time         `json:"dueAt,omitzero"` // Earliest exact calendar deadline.
}

type ConditionStatus struct {
	MaintenanceCondition
	State       DueState `json:"state"`
	Value       float64  `json:"value"`
	Minimum     float64  `json:"minimum"`
	Remaining   float64  `json:"remaining"` // Limit minus the supported minimum.
	Complete    bool     `json:"complete"`
	Conflict    bool     `json:"conflict,omitempty"`
	Provisional bool     `json:"provisional,omitempty"`
	MetricCertainty
	Source CounterSource `json:"source"`
	// Since is the known start of a calendar condition.
	Since              time.Time `json:"since,omitzero"`
	UnreachableWarning bool      `json:"unreachableWarning,omitempty"`
	DueAt              time.Time `json:"dueAt,omitzero"`
	// Reported is set while an incomplete counter hides a more urgent
	// reminder of the records the account started with.
	Reported *ReportedUsage `json:"reported,omitempty"`
}

// ReportedUsage is the consumption stated by the records before the takeover
// plus the uses counted since. Its interval start is not confirmed.
type ReportedUsage struct {
	Value float64  `json:"value"`
	State DueState `json:"state"`
}

// validate expects the location of the task's own zone.
func (a MaintenanceTask) validate(zone *time.Location) (time.Time, error) {
	if a.ID == "" || !a.Target.valid() || a.Start.IsZero() || a.Zone == "" {
		return time.Time{}, fmt.Errorf("invalid task identity, start or zone")
	}

	if a.Date != "" {
		if !a.OneOff || len(a.Conditions) > 0 || a.LeadDays < 0 || a.WarningPercent != nil {
			return time.Time{}, fmt.Errorf("invalid fixed deadline")
		}
		deadline, end, err := CivilRange(a.Date, a.Date, zone)
		if err != nil || !deadline.Before(end) {
			return time.Time{}, fmt.Errorf("invalid fixed date %q", a.Date)
		}
		return deadline, nil
	}
	if len(a.Conditions) == 0 || a.LeadDays != 0 || !catalog.ValidWarningPercent(a.WarningPercent) {
		return time.Time{}, fmt.Errorf("invalid conditions or warning")
	}
	for _, c := range a.Conditions {
		if err := catalog.ValidateCondition(string(c.Metric), c.Limit, c.Lead); err != nil {
			return time.Time{}, err
		}
		// The deadline must stay a representable date, the count exact.
		possible := validBalance(c.Metric, c.Limit)
		if c.Metric == ElapsedDays {
			lastDay := time.Date(9999, 12, 31, 0, 0, 0, 0, zone)
			possible = c.Limit <= float64(CalendarDays(a.Start, lastDay, zone))
		}
		if !possible {
			return time.Time{}, fmt.Errorf("limit for %s out of range", c.Metric)
		}
	}
	return time.Time{}, nil
}

func (c MaintenanceCondition) evaluate(counter Counter, percent float64) ConditionStatus {
	s := ConditionStatus{
		MaintenanceCondition: c, Value: counter.Value, Minimum: counter.Minimum,
		Remaining: c.Limit - counter.Minimum, Complete: counter.Complete,
		Conflict: counter.Conflict, Provisional: counter.Provisional, Source: counter.Source,
		MetricCertainty: counter.MetricCertainty,
	}
	s.UnreachableWarning = c.Lead == 0 && percent > 0 && c.Metric.Whole() && compareProgress(c.Limit-1, c.Limit, percent, 100) < 0
	s.State = c.due(s.Minimum, s.Complete, percent)
	return s
}

// due applies the condition's limit and early warning to a consumption.
func (c MaintenanceCondition) due(amount float64, complete bool, percent float64) DueState {
	warning := false
	switch {
	case c.Lead > 0:
		warning = c.Limit-amount <= float64(c.Lead)
	case percent > 0:
		warning = compareProgress(amount, c.Limit, percent, 100) >= 0
	}
	return dueState(amount, c.Limit, complete, warning)
}

// dueState is the one due rule of tasks, rotations and forecasts: a reached
// limit is due, a passed one overdue, and an unproven amount below both
// stays unclear.
func dueState(minimum, limit float64, complete, warning bool) DueState {
	switch {
	case minimum > limit:
		return Overdue
	case minimum == limit:
		return Due
	case warning:
		return DueSoon
	case !complete:
		return Unclear
	default:
		return Current
	}
}

func (s ConditionStatus) moreUrgent(other ConditionStatus) bool {
	if s.State != other.State {
		return duePriority(s.State) < duePriority(other.State)
	}
	return compareProgress(s.Minimum, s.Limit, other.Minimum, other.Limit) > 0
}

func duePriority(state DueState) int {
	switch state {
	case Overdue:
		return 0
	case Due:
		return 1
	case DueSoon:
		return 2
	case Unclear:
		return 3
	default:
		return 4
	}
}

// Compare unrounded decimal fractions. Cross multiplication avoids overflow
// for extreme limits and floating-point drift at exact warning thresholds.
func compareProgress(a, b, c, d float64) int {
	decimal := func(v float64) *big.Rat {
		r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'g', -1, 64))
		return r
	}
	return new(big.Rat).Mul(decimal(a), decimal(d)).Cmp(new(big.Rat).Mul(decimal(c), decimal(b)))
}
