package database

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A swap can install a different kind of part in an alternative slot.
// Follow all incoming parts of the atomic move, including any new fill.
func workshopReplacements(e workshop.Effects) []string {
	var parts []string
	if slices.ContainsFunc(e.Moves, func(m workshop.Move) bool { return m.ParentID == "" && m.GearID == "" }) {
		for _, m := range e.Moves {
			if m.ParentID != "" || m.GearID != "" {
				parts = append(parts, m.PartID)
			}
		}
	}
	for _, a := range e.Actions {
		switch a.Kind {
		case workshop.InitialFill:
			parts = append(parts, a.PartID)
		case workshop.RenewFill:
			parts = append(parts, a.ReplacementPartID)
		}
	}
	slices.Sort(parts)
	return slices.Compact(parts)
}

// withdrawnReplacements lists the parts that the request takes out of each
// recorded swap: all it installed when it is cancelled, otherwise those its
// correction leaves out and no other entry of the request mounts.
func withdrawnReplacements(recorded, requested []workshop.Operation) (withdrawn map[string][]string, changed map[string]bool, err error) {
	// A correction can itself be corrected or cancelled later in the request.
	last := map[string]workshop.Operation{}
	for _, op := range slices.Backward(requested) {
		if op.Supersedes != "" {
			final, ok := last[op.ID]
			if !ok {
				final = op
			}
			last[op.Supersedes] = final
		}
	}
	if len(last) == 0 {
		return nil, nil, nil
	}
	mounted := map[string]bool{}
	for _, op := range requested {
		if _, superseded := last[op.ID]; superseded || op.Kind != "move" && op.Kind != "work" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range e.Moves {
			mounted[m.PartID] = mounted[m.PartID] || m.ParentID != "" || m.GearID != ""
		}
		for _, part := range workshopReplacements(e) {
			mounted[part] = true
		}
	}
	withdrawn, changed = map[string][]string{}, map[string]bool{}
	for _, op := range recorded {
		final, ok := last[op.ID]
		if !ok {
			continue
		}
		changed[op.ID] = true
		if op.Kind != "move" && op.Kind != "work" {
			continue
		}
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return nil, nil, err
		}
		parts := workshopReplacements(e)
		if final.Kind != "cancel" {
			parts = slices.DeleteFunc(parts, func(part string) bool { return mounted[part] })
		}
		withdrawn[op.ID] = parts
	}
	return withdrawn, changed, nil
}

// Use the complete live history before the request, already ordered by
// effective time and rank. A service can legitimately survive in storage,
// but the owner must confirm that or edit the service in the same request.
func (s *workshopSnapshot) reviewReplacementFollowers(preview *WorkshopPreview, decisions map[string]string) (int, error) {
	withdrawn, changed, err := withdrawnReplacements(s.projection.Operations, preview.Operations)
	if err != nil {
		return 0, err
	}
	swaps := map[string][]string{}
	accepted := 0
	for _, op := range s.projection.Operations {
		for _, part := range withdrawn[op.ID] {
			swaps[part] = append(swaps[part], op.ID)
		}
		if len(swaps) == 0 || changed[op.ID] {
			continue
		}
		parts, err := workshopFollowerParts(op, swaps)
		if err != nil {
			return 0, err
		}
		// One decision covers an entire operation even if it serviced
		// several parts that were installed together.
		seen := map[string]bool{}
		for _, part := range parts {
			for _, swap := range swaps[part] {
				if seen[swap] {
					continue
				}
				seen[swap] = true
				key := "replacement:" + swap + ":" + op.ID
				if decision, ok := decisions[key]; ok {
					if decision != "retain" {
						return 0, invalidWorkshop(WorkshopInvalidDecision, nil)
					}
					accepted++
					continue
				}
				preview.Issues = append(preview.Issues, WorkshopIssue{
					Key: key, Code: "replacement_follower", Target: workshopPart(part),
					Severity: WorkshopBlocking, Choices: []string{"retain"},
					Parameters: map[string]any{"changeId": swap, "operationId": op.ID, "at": op.At, "kind": op.Kind},
				})
			}
		}
	}
	return accepted, nil
}

func workshopFollowerParts(op workshop.Operation, swaps map[string][]string) ([]string, error) {
	switch op.Kind {
	case "service":
		if op.Target.Kind != workshop.PartTarget || len(swaps[op.Target.ID]) == 0 {
			return nil, nil
		}
	case "work", "move":
	default:
		return nil, nil
	}
	e, err := workshop.DecodeEffects(op)
	if err != nil {
		return nil, err
	}
	if e.Service != nil && (e.Service.Event != nil || e.Service.Point != nil) {
		return []string{op.Target.ID}, nil
	}
	var parts []string
	for _, action := range e.Actions {
		parts = append(parts, action.PartID)
	}
	return parts, nil
}
