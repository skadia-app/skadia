package workshop

import (
	"fmt"
	"maps"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

type localPosition struct{ parent, slot string }

type activeFill struct {
	localPosition
	confirmed []string
}

type assemblyWork struct {
	active    map[string]activeFill
	occupants map[localPosition][]string
	known     map[localPosition]bool
}

func (r *assemblyReplay) checkDefinition(c Change, d AssemblyDefinition) {
	if d.Target.Kind != PartTarget {
		return
	}
	prev := r.definitions[d.Target]
	if prev.Target.ID != "" && prev.isFill() != d.isFill() {
		r.blockWork(c.ID, d.Target.ID, "", "incompatibleBehavior")
	}
	if d.Defaults != nil && d.Defaults.Behavior == catalog.BehaviorSet {
		if n, ok := d.Numbers[d.Defaults.QuantityAttribute]; ok && !positiveInteger(n) {
			r.blockWork(c.ID, d.Target.ID, "", "invalidSetSize")
		}
	}
}

// Check each final set of sibling edges at an operation boundary. A repair
// without a move never creates a gap in either physical or effective spans.
func (r *assemblyReplay) applyWork(c Change, op AssemblyChange) error {
	actions := map[string]AssemblyAction{}
	checkClosure := len(c.Moves) > 0 || len(op.Definitions) > 0
	for _, a := range op.Actions {
		if err := a.validate(); err != nil {
			return err
		}
		if _, dup := actions[a.PartID]; dup {
			return fmt.Errorf("multiple actions on part %q require separate orders", a.PartID)
		}
		actions[a.PartID] = a
		if a.Kind == KeepFill || a.Kind == RenewFill || a.Kind == DiscardFill {
			checkClosure = true
			if prev, ok := r.work.active[a.PartID]; !ok || prev.parent != a.ParentID {
				r.blockWork(c.ID, a.PartID, a.ParentID, "inactiveFill")
			}
		}
	}
	for _, s := range op.Statuses {
		if r.definitions[s.Target].isFill() && s.State != StatusNew {
			return fmt.Errorf("fill status follows its assembly")
		}
	}
	for _, d := range op.Definitions {
		if r.definitions[d.Target].isFill() && r.mounts[d.Target.ID].ParentID == "" {
			if _, existing := r.history.Fills[d.Target.ID]; !existing {
				r.blockWork(c.ID, d.Target.ID, "", "unmountedFill")
			}
		}
	}
	if checkClosure {
		r.checkFills(c, actions)
	}
	for _, a := range op.Actions {
		r.recordWork(c, a)
	}
	return nil
}

func (r *assemblyReplay) checkFills(c Change, actions map[string]AssemblyAction) {
	after := map[localPosition][]string{}
	current := map[string]activeFill{}
	for _, id := range slices.Sorted(maps.Keys(r.mounts)) {
		m := r.mounts[id]
		if m.ParentID == "" {
			continue
		}
		key := localPosition{m.ParentID, m.Slot}
		after[key] = append(after[key], id)
		if r.definitions[Target{PartTarget, id}].isFill() {
			current[id] = activeFill{localPosition: key}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.work.active)) {
		prev := r.work.active[id]
		next, retained := current[id]
		a := actions[id]
		switch {
		case !retained:
			replacement := after[prev.localPosition]
			switch {
			case a.Kind != RenewFill && a.Kind != DiscardFill:
				r.blockWork(c.ID, id, prev.parent, "chooseFillDisposition")
			case a.Kind == RenewFill && (len(replacement) != 1 || replacement[0] != a.ReplacementPartID || actions[a.ReplacementPartID].Kind != InitialFill):
				r.blockWork(c.ID, id, prev.parent, "invalidRenewal")
			case a.Kind == DiscardFill && len(replacement) > 0:
				r.blockWork(c.ID, id, prev.parent, "invalidRenewal")
			}
			r.history.Statuses = append(r.history.Statuses, StatusChange{Target: Target{PartTarget, id}, State: StatusConsumed, At: c.At, Order: c.Order})
		case next.localPosition != prev.localPosition:
			r.blockWork(c.ID, id, prev.parent, "fillTransfer")
		case a.Kind == DiscardFill || a.Kind == RenewFill:
			r.blockWork(c.ID, id, prev.parent, "fillStillMounted")
		}
	}
	for _, id := range slices.Sorted(maps.Keys(current)) {
		next := current[id]
		prev, existing := r.work.active[id]
		a := actions[id]
		old := r.legacy[id] || r.oldFills[id]
		switch {
		case existing || a.Kind == InitialFill:
		case old:
			// Legacy records predate initial fills. The fill continues with
			// an unknown initial volume and can be refilled.
			if _, ok := r.history.Fills[id]; !ok {
				r.history.Fills[id] = FillSummary{}
			}
		default:
			r.blockWork(c.ID, id, next.parent, "initialFillRequired")
		}

		parent := r.definitions[Target{PartTarget, next.parent}]
		slot, _ := parent.slot(next.slot)
		var changed, open, unknown bool
		for _, k := range slot.RequiresClosed {
			key := localPosition{next.parent, k}
			before, now := r.work.occupants[key], after[key]
			if len(before) > 0 && !slices.Equal(before, now) {
				changed = true
			}
			if len(now) == 0 {
				if r.work.known[key] {
					open = true
				} else if a.ConfirmedClosed || slices.Contains(prev.confirmed, k) || old {
					// An earlier confirmation cannot stand in for a newly required
					// sibling. A legacy fill was in use, so its assembly was closed.
					next.confirmed = append(next.confirmed, k)
				} else {
					unknown = true
				}
			}
		}
		switch {
		case open:
			r.blockWork(c.ID, id, next.parent, "openAssembly")
		case unknown:
			r.blockWork(c.ID, id, next.parent, "confirmClosed")
		case existing && changed && a.Kind != KeepFill:
			r.blockWork(c.ID, id, next.parent, "chooseFillDisposition")
		}
		current[id] = next
	}
	for key := range after {
		r.work.known[key] = true
	}
	r.work.occupants = after
	r.work.active = current
}

// Resolve service evidence at its own operation, even when an assembly is
// stored or a later replacement shares that exact instant.
func (r *assemblyReplay) checkWorkAvailability() {
	for _, e := range r.history.Events {
		if e.Kind == DiscardFill || e.Kind == RenewFill {
			continue
		}
		state := r.history.Lifecycle.AtOrder(Target{PartTarget, e.PartID}, e.At, e.Order)
		if state.ParentID != e.ParentID {
			r.blockWork(e.ChangeID, e.PartID, e.ParentID, "missingMount")
		}
		if e.PurchaseGearID != "" {
			source := r.history.Lifecycle.AtOrder(Target{GearTarget, e.PurchaseGearID}, e.At, e.Order)
			if source.State == StatusRetired {
				r.blockWork(e.ChangeID, e.PartID, e.ParentID, "inactivePurchase")
			}
		}
	}
}
