package workshop

import (
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// ClassifyGearType deliberately ignores names, scopes and key prefixes.
// The legacy electric bike key predates the catalog.
func ClassifyGearType(c gear.AccountCatalog, key string) string {
	r := c.WorkshopCatalog()
	_, equipment := r.GearTypes[key]
	_, component := r.ComponentTypes[key]
	equipment = equipment || key == "e_bike"
	switch {
	case equipment && component:
		return "ambiguous"
	case equipment:
		return ""
	case component:
		return "componentOnly"
	default:
		return "unknown"
	}
}

// ConversionInput contains decisions only. Mounts are explicit, separately
// dated changes in the same request, including historical corrections.
type ConversionInput struct {
	Action               string             `json:"action"`
	TypeKey              string             `json:"typeKey,omitempty"`
	PartID               string             `json:"partId,omitempty"`
	ConfirmIdentity      bool               `json:"confirmIdentity,omitempty"`
	OpeningChoices       map[Metric]string  `json:"openingChoices,omitempty"`
	AdditionalActivities []string           `json:"additionalActivities,omitempty"`
	ReplacedMounts       []Span             `json:"replacedMounts,omitempty"`
	ChildIDs             []string           `json:"childIds,omitempty"`
	EventChoices         []ConversionChoice `json:"eventChoices,omitempty"`
}

// Conversion keeps the original gear row as the stable import origin. Only
// direct activity roles leave their source table. Preserve them in full as
// evidence, without adding them to the destination equipment's assignments.
type Conversion struct {
	ConversionInput
	SourceGearID  string                 `json:"sourceGearId"`
	SourceTypeKey string                 `json:"sourceTypeKey"`
	Scope         string                 `json:"scope,omitempty"`
	Assignments   []ConversionAssignment `json:"assignments,omitempty"`
	DocumentIDs   []string               `json:"documentIds,omitempty"`
}

type ConversionAssignment struct {
	OriginalID          string         `json:"originalId"`
	ActivityID          string         `json:"activityId"`
	RoleKey             string         `json:"roleKey"`
	SlotKey             *string        `json:"slotKey,omitempty"`
	Quantity            float64        `json:"quantity"`
	Source              string         `json:"source"`
	Attributes          map[string]any `json:"attributes,omitempty"`
	StartOffsetS        *int           `json:"startOffsetS,omitempty"`
	EndOffsetS          *int           `json:"endOffsetS,omitempty"`
	DistanceMOverride   *float64       `json:"distanceMOverride,omitempty"`
	MovingTimeSOverride *int64         `json:"movingTimeSOverride,omitempty"`
	CreatedAt           time.Time      `json:"createdAt"`
	UpdatedAt           time.Time      `json:"updatedAt"`
}

func (v Conversion) Destination() Target {
	if v.Action == "keep" {
		return Target{GearTarget, v.SourceGearID}
	}
	return Target{PartTarget, v.PartID}
}

func (v Conversion) Validate(target Target) error {
	if v.SourceGearID == "" || target != (Target{GearTarget, v.SourceGearID}) || v.SourceTypeKey == "" {
		return fmt.Errorf("invalid conversion source")
	}
	switch v.Action {
	case "keep":
		if v.TypeKey == "" || v.Scope == "" || v.PartID != "" || v.ConfirmIdentity ||
			len(v.Assignments)+len(v.DocumentIDs)+len(v.EventChoices)+len(v.ChildIDs)+len(v.OpeningChoices)+len(v.ReplacedMounts)+len(v.AdditionalActivities) > 0 {
			return fmt.Errorf("invalid equipment reclassification")
		}
		return nil
	case "convert", "link":
		if v.TypeKey != "" || v.Scope != "" || v.PartID == "" || (v.Action == "link") != v.ConfirmIdentity {
			return fmt.Errorf("invalid conversion destination")
		}
	default:
		return fmt.Errorf("unknown conversion action")
	}
	for metric, choice := range v.OpeningChoices {
		if !metric.Is(gearmetrics.Counter) || (choice != "source" && choice != "target") {
			return fmt.Errorf("invalid opening choice")
		}
	}
	if !catalog.Unique(v.AdditionalActivities) || !catalog.Unique(v.ChildIDs) || !catalog.Unique(v.DocumentIDs) {
		return fmt.Errorf("missing or duplicate conversion reference")
	}
	if slices.Contains(v.ChildIDs, v.PartID) {
		return fmt.Errorf("conversion would create a cycle")
	}
	mounts := map[Span]bool{}
	for _, m := range v.ReplacedMounts {
		m.Start, m.End = m.Start.UTC(), m.End.UTC()
		if mounts[m] || m.PartID != v.PartID || m.GearID == "" || m.Start.IsZero() || (!m.End.IsZero() && !m.End.After(m.Start)) {
			return fmt.Errorf("invalid replaced interval")
		}
		mounts[m] = true
	}
	seen := map[string]bool{}
	for _, a := range v.Assignments {
		if a.OriginalID == "" || a.ActivityID == "" || seen[a.OriginalID] || a.RoleKey == "" {
			return fmt.Errorf("invalid conversion assignment")
		}
		seen[a.OriginalID] = true
	}
	return validateConversionChoices(v.EventChoices)
}

func (v Conversion) transfer() identityTransfer {
	return identityTransfer{Source: Target{GearTarget, v.SourceGearID}, Target: v.Destination(),
		OpeningChoices: v.OpeningChoices, EventChoices: v.EventChoices}
}

// ApplyOpenings moves a single balance per metric. Both source operations
// remain in the journal. Reject a correction that invalidates a prior choice.
func (v Conversion) ApplyOpenings(p *Projection) error {
	if v.Action == "keep" {
		return nil
	}
	return v.transfer().applyOpenings(p)
}

// TransferChildren rewrites only the working copy of the mount graph. The
// caller rebuilds and validates the whole graph, including earlier periods.
func (v Conversion) TransferChildren(changes []Change) {
	if v.Action == "keep" {
		return
	}
	for i, c := range changes {
		copied := false
		for j, m := range c.Moves {
			if m.GearID != v.SourceGearID || !slices.Contains(v.ChildIDs, m.PartID) {
				continue
			}
			if !copied {
				changes[i].Moves = slices.Clone(c.Moves)
				copied = true
			}
			m.GearID, m.ParentID = "", v.PartID
			changes[i].Moves[j] = m
		}
	}
}

func (v *Conversion) Remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	r.ref(GearTarget, &v.SourceGearID)
	r.ref(PartTarget, &v.PartID)
	r.refs(PartTarget, v.ChildIDs)
	r.refs(legacyDocument, v.DocumentIDs)
	r.refs(activityRecord, v.AdditionalActivities)
	for i := range v.Assignments {
		r.ref(activityRecord, &v.Assignments[i].ActivityID)
	}
	for i := range v.ReplacedMounts {
		m := &v.ReplacedMounts[i]
		r.ref(GearTarget, &m.GearID)
		r.ref(PartTarget, &m.PartID)
	}
	r.choices(v.EventChoices)
	return r.err
}
