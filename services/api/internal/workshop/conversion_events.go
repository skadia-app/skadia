package workshop

import (
	"fmt"
	"slices"
	"time"
)

// Record identifies an operation or a legacy table row. Key is the task,
// measurement or posting category. A payer is independent of the target.
type ConversionEvent struct {
	Record          LegacyReference `json:"record"`
	Target          Target          `json:"target"`
	Kind            string          `json:"kind"`
	At              time.Time       `json:"at,omitzero"`
	Key             string          `json:"key,omitempty"`
	PostingID       string          `json:"postingId,omitempty"`
	MergedPostingID string          `json:"mergedPostingId,omitempty"`
	Amount          string          `json:"amount,omitempty"`
	PayerGearID     string          `json:"payerGearId,omitempty"`
	Storage         bool            `json:"storage,omitempty"`
	Hundredths      *int64          `json:"hundredths,omitempty"`
	Currency        string          `json:"currency,omitempty"`
	DocumentIDs     []string        `json:"documentIds,omitempty"`
	// day is the calendar date of At in the workshop zone that decides
	// the pairing. ServiceLedger.ConversionEvents sets it.
	day string
	// revisions lists the operations that recorded the current values.
	revisions []string
}

type ConversionChoice struct {
	Source   LegacyReference `json:"source"`
	Target   LegacyReference `json:"target"`
	Decision string          `json:"decision"`
}

type conversionPair struct{ source, target LegacyReference }

func validateConversionChoices(choices []ConversionChoice) error {
	seen := map[conversionPair]bool{}
	merged := map[LegacyReference]bool{}
	for _, e := range choices {
		k := conversionPair{e.Source, e.Target}
		if seen[k] || e.Source == e.Target || e.Source.ID == "" || e.Target.ID == "" || e.Source.Kind == "" || e.Target.Kind == "" {
			return fmt.Errorf("invalid event pair")
		}
		seen[k] = true
		switch e.Decision {
		case "same":
			if merged[e.Source] || merged[e.Target] {
				return fmt.Errorf("ambiguous event pair")
			}
			merged[e.Source], merged[e.Target] = true, true
		case "separate":
		default:
			return fmt.Errorf("unknown event decision")
		}
	}
	return nil
}

func (a ConversionEvent) suspect(b ConversionEvent) bool {
	if a.Kind != b.Kind {
		return false
	}
	for _, id := range a.DocumentIDs {
		if slices.Contains(b.DocumentIDs, id) {
			return true
		}
	}
	if a.Key != "" && b.Key != "" && a.Key != b.Key {
		return false
	}
	if !a.At.IsZero() && !b.At.IsZero() && a.calendarDay() != b.calendarDay() {
		return false
	}
	if a.Kind == "posting" && a.differentAmount(b) {
		return false
	}
	return true
}

// calendarDay falls back to UTC only for events not obtained from a ledger.
func (e ConversionEvent) calendarDay() string {
	if e.day != "" {
		return e.day
	}
	return e.At.UTC().Format(time.DateOnly)
}

// withCalendarDays dates every event in the given workshop zone.
func withCalendarDays(events []ConversionEvent, zone *time.Location) []ConversionEvent {
	if zone == nil {
		zone = time.UTC
	}
	for i := range events {
		events[i].day = ""
		if !events[i].At.IsZero() {
			events[i].day = events[i].At.In(zone).Format(time.DateOnly)
		}
	}
	return events
}

// MergeEvents projects matching events once without destroying either
// source record. A suspected pair stays separate until explicitly resolved.
func (v Conversion) MergeEvents(events []ConversionEvent) ([]ConversionEvent, []ConversionConflict) {
	if v.Action == "keep" {
		return slices.Clone(events), nil
	}
	return v.transfer().mergeEvents(events)
}
