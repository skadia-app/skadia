package workshop

import (
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// Merge records that the operation target and PrimaryID are the same
// physical item. Both are equipment or both are parts. The target keeps its
// UUID and import keys as a retired alias. Its history moves to the primary:
// mounts, openings, maintenance, readings, charges, documents and, for
// equipment, the direct activity roles. ActivityIDs and DocumentIDs list the
// rows moved at confirmation. The choices are fixed in the journal so the
// merge replays identically after a restore.
type Merge struct {
	PrimaryID   string   `json:"primaryId"`
	ActivityIDs []string `json:"activityIds"`
	DocumentIDs []string `json:"documentIds"`
	// OpeningChoices holds "source" or "primary" for each metric where both
	// records carry a different opening balance.
	OpeningChoices map[Metric]string  `json:"openingChoices,omitempty"`
	EventChoices   []ConversionChoice `json:"eventChoices,omitempty"`
}

func (m Merge) validate(op Operation) error {
	if !op.Target.valid() ||
		m.PrimaryID == "" || m.PrimaryID == op.Target.ID || op.Supersedes != "" || op.BeforeID != "" {
		return fmt.Errorf("invalid merge")
	}
	if op.Target.Kind == PartTarget && len(m.ActivityIDs) > 0 {
		return fmt.Errorf("parts have no direct activity roles")
	}
	for metric, choice := range m.OpeningChoices {
		if !metric.Is(gearmetrics.Counter) || choice != "source" && choice != "primary" {
			return fmt.Errorf("invalid opening choice")
		}
	}
	if !catalog.Unique(m.ActivityIDs) || !catalog.Unique(m.DocumentIDs) {
		return fmt.Errorf("missing or duplicate merge reference")
	}
	return validateConversionChoices(m.EventChoices)
}

// rewriteMoves attributes every recorded mount of a merged record to its
// primary. The caller compares the rebuilt graph with the original one.
func rewriteMoves(changes []Change, t identityTransfer) {
	for i, c := range changes {
		copied := false
		for j, m := range c.Moves {
			next := m
			if t.Source.Kind == GearTarget && m.GearID == t.Source.ID {
				next.GearID = t.Target.ID
			}
			if t.Source.Kind == PartTarget {
				if m.PartID == t.Source.ID {
					next.PartID = t.Target.ID
				}
				if m.ParentID == t.Source.ID {
					next.ParentID = t.Target.ID
				}
			}
			if next.PartID == m.PartID && next.GearID == m.GearID && next.ParentID == m.ParentID {
				continue
			}
			if !copied {
				changes[i].Moves = slices.Clone(c.Moves)
				copied = true
			}
			changes[i].Moves[j] = next
		}
	}
}
