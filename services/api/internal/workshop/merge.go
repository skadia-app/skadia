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

// Transfer describes the merge in the terms shared with conversions.
func (m Merge) transfer(source Target) identityTransfer {
	t := identityTransfer{Source: source, Target: Target{source.Kind, m.PrimaryID}, EventChoices: m.EventChoices, merge: true}
	if len(m.OpeningChoices) > 0 {
		t.OpeningChoices = map[Metric]string{}
		for metric, choice := range m.OpeningChoices {
			t.OpeningChoices[metric] = map[string]string{"source": "source", "primary": "target"}[choice]
		}
	}
	return t
}

// MergeEvents pairs the events of both records like a conversion does.
func (m Merge) MergeEvents(source Target, events []ConversionEvent) ([]ConversionEvent, []ConversionConflict) {
	return m.transfer(source).mergeEvents(events)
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

// RenameMerged maps a direct span recorded before a merge onto the record
// that holds it afterwards.
func RenameMerged(span DirectSpan, source, primary Target) DirectSpan {
	if source.Kind == GearTarget && span.GearID == source.ID {
		span.GearID = primary.ID
	}
	if source.Kind == PartTarget {
		if span.PartID == source.ID {
			span.PartID = primary.ID
		}
		if span.ParentID == source.ID {
			span.ParentID = primary.ID
		}
	}
	return span
}

// validateMerges checks only invariants of the journal itself. Whether a
// record may be merged is decided once, when the merge is confirmed. Later
// operations never re-evaluate that decision, so the account keeps replaying
// whatever is recorded on the primary afterwards. A merged record receives
// no later history and is never the primary of another merge.
func (p Projection) validateMerges(recorded []Operation, effects map[string]Effects) error {
	if len(p.Merges) == 0 {
		return nil
	}
	merged := map[Target]int64{}
	for _, op := range recorded {
		if op.Kind == "merge" {
			merged[op.Target] = op.Sequence
		}
	}
	for source, primary := range p.Merges {
		if p.Identities[source] == nil || p.Identities[primary] == nil || p.Merges[primary] != (Target{}) ||
			source.Kind == GearTarget && p.Redirects[primary.ID] != "" {
			return fmt.Errorf("unresolved merge of %s", source.ID)
		}
	}
	for _, op := range recorded {
		if op.Kind == "merge" {
			continue
		}
		touched := []Target{op.Target}
		for _, m := range effects[op.ID].Moves {
			touched = append(touched, Target{PartTarget, m.PartID}, Target{PartTarget, m.ParentID}, Target{GearTarget, m.GearID})
		}
		for _, t := range touched {
			if at, ok := merged[t]; ok && op.Sequence >= at {
				return contradiction(fmt.Errorf("change to merged record %s", t.ID), op.entry())
			}
		}
	}
	for _, span := range p.Timeline.Direct {
		if p.Merges[Target{GearTarget, span.GearID}] != (Target{}) || p.Merges[Target{PartTarget, span.PartID}] != (Target{}) ||
			p.Merges[Target{PartTarget, span.ParentID}] != (Target{}) {
			return contradiction(fmt.Errorf("unresolved mount on merged record"), entryAt(span.Start, span.StartOrder, Target{PartTarget, span.PartID}))
		}
	}
	for _, e := range p.Assembly.Events {
		for _, id := range []string{e.PartID, e.ParentID, e.ReplacementPartID} {
			if p.Merges[Target{PartTarget, id}] != (Target{}) {
				return contradiction(fmt.Errorf("assembly work on merged part"), entryAt(e.At, e.Order, Target{PartTarget, e.PartID}))
			}
		}
		if p.Merges[Target{GearTarget, e.PurchaseGearID}] != (Target{}) {
			return contradiction(fmt.Errorf("purchase by merged equipment"), entryAt(e.At, e.Order, Target{PartTarget, e.PartID}))
		}
	}
	return nil
}
