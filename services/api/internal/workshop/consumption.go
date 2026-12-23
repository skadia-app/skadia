package workshop

import (
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

const (
	InitialFill        = "initialFill"
	Refill             = "refill"
	KeepFill           = "keepFill"
	RenewFill          = "renewFill"
	DiscardFill        = "discardFill"
	PartialReplacement = "partialReplacement"
	AssemblyRepair     = "repair"
)

// AssemblyAction records work on one specific part at its immediate parent.
// A renewal names the departing fill and the replacement, which also needs
// its own initialFill in this change. Separate ordered changes distinguish
// multiple refills at one instant. Only explicit task selections reset work.
// The caller validates task and posting references against the same account
// and records them atomically. Funding references never create a second cost.
type AssemblyAction struct {
	Kind                 string   `json:"kind"`
	PartID               string   `json:"partId"`
	ParentID             string   `json:"parentId"`
	ReplacementPartID    string   `json:"replacementPartId,omitempty"`
	ConfirmedClosed      bool     `json:"confirmedClosed,omitempty"`
	Volume               float64  `json:"volume,omitempty"`
	Unit                 string   `json:"unit,omitempty"`
	PurchaseGearID       string   `json:"purchaseGearId,omitempty"`
	FundingPostingID     string   `json:"fundingPostingId,omitempty"`
	PostingIDs           []string `json:"postingIds,omitempty"`
	TaskIDs              []string `json:"taskIds,omitempty"`
	Count                int64    `json:"count,omitempty"`
	ConfirmedUnknownSize bool     `json:"confirmedUnknownSize,omitempty"`
	Side                 string   `json:"side,omitempty"`
	Position             string   `json:"position,omitempty"`
	Note                 string   `json:"note,omitempty"`
}

// AssemblyEvent keeps the size at the time of a partial repair. Nil means
// the size was unknown, independently of any later observations.
type AssemblyEvent struct {
	AssemblyAction
	ChangeID string    `json:"changeId"`
	At       time.Time `json:"at"`
	Order    int64     `json:"order"`
	SetSize  *int64    `json:"setSize,omitempty"`
	VolumeML float64   `json:"volumeMl,omitempty"`
}

// Supplied volumes describe work, never an estimate of remaining material.
// InitialML is nil for a fill taken over from records without an initial fill.
// Started is the initial fill's instant; the view shows it as Since, the
// local date. RefillCount counts refills of this fill. A renewal starts a
// new fill part with its own summary.
type FillSummary struct {
	InitialML   *float64       `json:"initialMl,omitempty"`
	RefilledML  float64        `json:"refilledMl"`
	LastRefill  *AssemblyEvent `json:"lastRefill,omitempty"`
	RefillCount int            `json:"refillCount"`
	Since       string         `json:"since,omitempty"`
	Started     time.Time      `json:"-"`
}

// FillAt returns the amounts of a fill as recorded up to an instant, which
// itself counts. A fill that starts later does not exist yet.
func (h AssemblyHistory) FillAt(partID string, at time.Time) (FillSummary, bool) {
	fill, ok := h.Fills[partID]
	if !ok || fill.Started.After(at) {
		return FillSummary{}, false
	}
	if fill.LastRefill == nil || !fill.LastRefill.At.After(at) {
		return fill, true
	}
	fill.RefilledML, fill.RefillCount, fill.LastRefill = 0, 0, nil
	for _, event := range h.Events {
		if event.Kind == Refill && event.PartID == partID && !event.At.After(at) {
			fill.RefilledML += event.VolumeML
			fill.RefillCount++
			fill.LastRefill = &event
		}
	}
	return fill, true
}

func (a AssemblyAction) validate() error {
	switch a.Kind {
	case InitialFill, Refill, KeepFill, RenewFill, DiscardFill, PartialReplacement, AssemblyRepair:
	default:
		return fmt.Errorf("unknown assembly action %q", a.Kind)
	}
	switch {
	case a.PartID == "" || a.ParentID == "" || a.PartID == a.ParentID:
		return fmt.Errorf("assembly work requires a distinct part and parent")
	case (a.Kind == RenewFill) != (a.ReplacementPartID != "") || a.ReplacementPartID == a.PartID:
		return fmt.Errorf("invalid replacement reference")
	case a.ConfirmedClosed && a.Kind != InitialFill && a.Kind != KeepFill:
		return fmt.Errorf("unexpected closure confirmation")
	case a.Kind != InitialFill && a.Kind != Refill && (a.Volume != 0 || a.Unit != "" || a.PurchaseGearID != "" || a.FundingPostingID != ""):
		return fmt.Errorf("unexpected material withdrawal")
	case a.Kind != PartialReplacement && (a.Count != 0 || a.ConfirmedUnknownSize || a.Side != "" || a.Position != ""):
		return fmt.Errorf("unexpected set repair details")
	case !catalog.Unique(a.TaskIDs) || !catalog.Unique(a.PostingIDs) || slices.Contains(a.PostingIDs, a.FundingPostingID):
		return fmt.Errorf("duplicate or empty service or posting reference")
	case len(a.TaskIDs) > 0 && a.Kind != PartialReplacement && a.Kind != Refill && a.Kind != AssemblyRepair && a.Kind != KeepFill:
		return fmt.Errorf("cannot reset tasks when replacing a fill")
	}
	return nil
}

func (r *assemblyReplay) recordWork(c Change, a AssemblyAction) {
	part := r.definition(Target{PartTarget, a.PartID})
	m := r.mounts[a.PartID]
	event := AssemblyEvent{AssemblyAction: a, ChangeID: c.ID, At: c.At, Order: c.Order}
	issue := func(code string) { r.blockWork(c.ID, a.PartID, a.ParentID, code) }
	switch a.Kind {
	case PartialReplacement, AssemblyRepair:
		if m.ParentID != a.ParentID || part.Defaults == nil {
			issue("missingMount")
			return
		}
		if part.isFill() {
			issue("invalidRepair")
			return
		}
		if a.Kind == PartialReplacement {
			if part.Defaults.Behavior != catalog.BehaviorSet {
				issue("notSet")
				return
			}
			size, known := part.Numbers[part.Defaults.QuantityAttribute]
			if known && positiveInteger(size) {
				event.SetSize = new(int64(size))
			}
			switch {
			case a.Count <= 0 || a.Count > 1<<53-1:
				issue("invalidCount")
			case !known && !a.ConfirmedUnknownSize:
				issue("confirmUnknownSize")
			case known && float64(a.Count) == size:
				issue("replaceSet")
			case known && float64(a.Count) > size:
				issue("invalidCount")
			}
		}
	case InitialFill, Refill:
		if !part.isFill() || m.ParentID != a.ParentID {
			issue("inactiveFill")
			return
		}
		summary, exists := r.history.Fills[a.PartID]
		if (a.Kind == Refill) != exists {
			issue("inactiveFill")
			return
		}
		if a.PurchaseGearID != "" {
			purchase := r.definition(Target{GearTarget, a.PurchaseGearID})
			if !purchase.matches(r.registry, part.Defaults.SourceGearType) {
				issue("incompatiblePurchase")
				return
			}
		}
		ml := a.Volume
		if a.Unit == "l" {
			ml *= 1000
		}
		if (a.Unit != "ml" && a.Unit != "l") || ml <= 0 || !validAmount(ml) || !validAmount(summary.RefilledML+ml) {
			issue("invalidVolume")
			return
		}
		event.VolumeML = ml
		if a.Kind == InitialFill {
			summary.InitialML = &ml
			summary.Started = event.At
		} else {
			summary.RefilledML += ml
			summary.LastRefill = &event
			summary.RefillCount++
		}
		r.history.Fills[a.PartID] = summary
	}
	r.history.Events = append(r.history.Events, event)
}

func (r *assemblyReplay) blockWork(change, part, parent, code string) {
	i := AssemblyIssue{ChangeID: change, PartID: part, Code: code, Blocking: true}
	if parent != "" {
		i.Parent = Target{PartTarget, parent}
	}
	r.history.Issues = append(r.history.Issues, i)
}
