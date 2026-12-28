package workshop

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

var sharedCatalog = sync.OnceValue(gear.Schema.WorkshopCatalog)

// layoutCatalog holds the layouts of the shared catalog and the account's own.
func layoutCatalog(personal *gear.PersonalCatalog) catalog.Registry {
	r := sharedCatalog()
	if personal != nil && len(personal.Templates) > 0 {
		r.Templates = maps.Clone(r.Templates)
		for _, t := range personal.Templates {
			r.Templates[t.Key] = t
		}
	}
	return r
}

// All templates and defaults come from the version attached to the identity.
// A later edit to an account catalog cannot reclassify an older installation.
func (p *Projection) replayInventory(steps []AssemblyChange) error {
	initial := map[Target]AssemblyDefinition{}
	if p.Legacy != nil {
		for _, item := range p.Legacy.Inventory {
			d := item.Definition
			initial[d.Target] = d
		}
	}
	// The first declaration says what the item has always been, so an
	// earlier mount can be recorded later. Edits keep their date, also one
	// before the declaration, which then no longer applies at its own. A
	// fill exists only from its first filling.
	edited := map[Target]Change{}
	for _, step := range steps {
		for _, d := range step.Definitions {
			if first, known := edited[d.Target]; !known || compareBoundary(step.At, step.Order, first.At, first.Order) < 0 {
				edited[d.Target] = step.Change
			}
		}
	}
	steps = slices.Clone(steps)
	for i, step := range steps {
		steps[i].Definitions = slices.DeleteFunc(slices.Clone(step.Definitions), func(d AssemblyDefinition) bool {
			if _, known := initial[d.Target]; known || d.isFill() {
				return false
			}
			initial[d.Target] = d
			first := edited[d.Target]
			return compareBoundary(first.At, first.Order, step.At, step.Order) < 0
		})
	}
	for i := range p.Statuses {
		gear := &p.Statuses[i].GearID
		*gear = p.current(Target{GearTarget, *gear}).ID
	}
	layouts := layoutCatalog(p.Catalog)
	h, err := replayAssemblies(catalog.Registry{}, layouts, steps, initial, p.Statuses, p.Legacy)
	if err != nil {
		return err
	}
	p.Assembly = h
	p.Definitions = initial
	p.Timeline, p.Lifecycle, p.Statuses = h.Timeline, h.Lifecycle, h.Statuses
	p.Changes = nil
	for _, c := range h.Changes {
		if len(c.Moves) > 0 {
			p.Changes = append(p.Changes, c)
		}
	}
	for _, op := range p.Operations {
		if op.Kind == "status" && op.Target.Kind == PartTarget && p.Definitions[op.Target].isFill() {
			return contradiction(fmt.Errorf("fill status follows its assembly"), op.entry())
		}
	}
	return nil
}

// Declarations and their initial filling use distinct operation IDs but
// describe a single physical event inside one atomic confirmation.
func inventorySteps(p *Projection, recorded []Operation, effects map[string]Effects, projected map[string][]AssemblyDefinition) ([]AssemblyChange, error) {
	var out []AssemblyChange
	if p.Legacy != nil {
		for _, c := range p.Legacy.Baseline {
			out = append(out, AssemblyChange{Change: c, Legacy: true})
		}
	}
	type fillKey struct {
		request, id string
		at          time.Time
	}
	fills := map[fillKey]AssemblyDefinition{}
	for _, op := range recorded {
		e := effects[op.ID]
		// Unactivated archives predate technical snapshots. Keep their
		// unresolved types as evidence without authorizing new mounts.
		step := AssemblyChange{Legacy: p.Legacy == nil && len(p.Identities) == 0, ID: op.ID, At: op.At, Order: op.Order, Moves: e.Moves, Actions: e.Actions}
		if defs := projected[op.ID]; defs != nil {
			step.Definitions = defs
		} else if i := e.Identity; i != nil {
			d := i.Definition
			if d.isFill() && op.Kind != "edit" {
				fills[fillKey{op.RequestID, op.Target.ID, op.At}] = d
			} else {
				step.Definitions = append(step.Definitions, d)
			}
		}
		for _, a := range e.Actions {
			if a.Kind == InitialFill {
				key := fillKey{op.RequestID, a.PartID, op.At}
				if d, ok := fills[key]; ok {
					step.Definitions = append(step.Definitions, d)
					delete(fills, key)
				}
			}
		}
		if len(step.Moves)+len(step.Definitions)+len(step.Actions) > 0 {
			out = append(out, step)
		}
	}
	if len(fills) > 0 {
		return nil, fmt.Errorf("a new fill needs an initial volume and mount in the same request")
	}
	return out, nil
}
