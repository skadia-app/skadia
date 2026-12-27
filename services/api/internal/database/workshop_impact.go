package database

import (
	"cmp"
	"reflect"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type workshopUseKey struct {
	target   workshop.Target
	activity string
}

type workshopCredit struct {
	gear, position, first string
	provisional           bool
	// Only these readings differ between assignments of one activity.
	distance, moving workshop.Reading
}

func creditOf(u workshop.Use) workshopCredit {
	return workshopCredit{u.GearID, u.Position, u.FirstActivityID, u.Provisional, u.Reading(workshop.DistanceM), u.Reading(workshop.MovingTimeS)}
}

// Compare multisets without losing chronological order in the preview.
// A backdated change can alter descendant spans even without activity data.
func changedSpans[T comparable](spans, others []T) []T {
	counts := make(map[T]int, len(others))
	for _, span := range others {
		counts[span]++
	}
	var out []T
	for _, span := range spans {
		if counts[span] > 0 {
			counts[span]--
			continue
		}
		out = append(out, span)
	}
	return out
}

// changedMounts lists the physical attachments and the mountings of a that
// b does not have, with the usage of a in each. A mounting joins the
// effective spans whose position was only documented later, so that the
// preview names its real start.
func changedMounts(a, b workshop.Projection, mountsA, mountsB []WorkshopMount, usage workshop.UsageIndex) (WorkshopMountChanges, error) {
	out := WorkshopMountChanges{Direct: changedSpans(a.Timeline.Direct, b.Timeline.Direct)}
	for _, m := range changedSpans(mountsA, mountsB) {
		c, err := usage.Counters(workshop.CounterQuery{Target: workshopPart(m.PartID), Mode: workshop.Period, GearID: m.GearID, Start: m.Start, End: m.End,
			Openings: a.Openings[workshopPart(m.PartID)]})
		if err != nil {
			return out, err
		}
		out.Effective = append(out.Effective, WorkshopMountUse{WorkshopMount: m, Activities: c[workshop.Uses].Value,
			DistanceM: c[workshop.DistanceM].Value, MovingTimeS: c[workshop.MovingTimeS].Value,
			Totals: WorkshopTotals{workshop.Uses: c[workshop.Uses], workshop.DistanceM: c[workshop.DistanceM], workshop.MovingTimeS: c[workshop.MovingTimeS]}})
	}
	return out, nil
}

// evaluateImpact compares the recorded state, with its usage old, with the
// planned projection p and returns the usage in p.
func (s *workshopSnapshot) evaluateImpact(preview *WorkshopPreview, p workshop.Projection, old workshopUsage) (workshopUsage, error) {
	current, err := s.usage(p)
	if err != nil {
		return current, err
	}
	at := time.Now().UTC()
	previousService, err := s.projection.Services.Evaluate(s.projection, old.index, at)
	if err != nil {
		return current, err
	}
	currentService, err := p.Services.Evaluate(p, current.index, at)
	if err != nil {
		return current, err
	}
	preview.ServiceImpact = workshop.ServiceChanges(previousService, currentService)
	preview.CostImpact = workshop.CostChanges(s.projection.Costs, p.Costs)
	recorded := sortedMounts(mountsByPart(s.projection, effectiveByPart(s.projection)))
	planned := sortedMounts(mountsByPart(p, effectiveByPart(p)))
	if preview.MountImpact.Before, err = changedMounts(s.projection, p, recorded, planned, old.index); err != nil {
		return current, err
	}
	if preview.MountImpact.After, err = changedMounts(p, s.projection, planned, recorded, current.index); err != nil {
		return current, err
	}
	// A pre-existing discrepancy is evidence for review. A new status
	// contradiction would invalidate a confirmed assignment and blocks saving.
	prior := map[workshop.AssignmentConflict]bool{}
	for _, c := range old.conflicts {
		prior[c] = true
	}
	for _, c := range current.conflicts {
		if prior[c] || c.State == workshop.StatusUnknown {
			continue
		}
		severity := WorkshopBlocking
		if preview.Legacy != nil {
			severity = WorkshopWarning
		}
		preview.Issues = append(preview.Issues, WorkshopIssue{Key: "assignment:" + c.GearID + ":" + c.ActivityID,
			Code: "activity_status_conflict", Target: workshop.Target{Kind: workshop.GearTarget, ID: c.GearID}, Severity: severity,
			Parameters: map[string]any{"activityId": c.ActivityID, "state": c.State, "at": c.StartedAt}})
	}
	changes := map[workshop.Target][]string{}
	priorUsage := make(map[workshopUseKey]workshopCredit, len(old.uses))
	for _, u := range old.uses {
		priorUsage[workshopUseKey{u.Target, u.ActivityID}] = creditOf(u)
	}
	for _, u := range current.uses {
		key := workshopUseKey{u.Target, u.ActivityID}
		previous, exists := priorUsage[key]
		if !exists || previous != creditOf(u) {
			changes[u.Target] = append(changes[u.Target], u.ActivityID)
		}
		delete(priorUsage, key)
	}
	for key := range priorUsage {
		changes[key.target] = append(changes[key.target], key.activity)
	}
	for _, item := range s.items {
		target := item.Target
		ids := changes[target]
		if len(ids) == 0 && reflect.DeepEqual(s.projection.Openings[target], p.Openings[target]) {
			continue
		}
		slices.Sort(ids)
		before, err := old.lifetime(s.projection, target)
		if err != nil {
			return current, err
		}
		after, err := current.lifetime(p, target)
		if err != nil {
			return current, err
		}
		preview.Impact = append(preview.Impact, WorkshopImpact{Target: target, Activities: ids, Before: before, After: after})
	}
	slices.SortFunc(preview.Impact, func(a, b WorkshopImpact) int {
		return cmp.Or(cmp.Compare(a.Target.Kind, b.Target.Kind), cmp.Compare(a.Target.ID, b.Target.ID))
	})
	return current, nil
}
