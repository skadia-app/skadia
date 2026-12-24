package workshop

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

var errInvalidType = errors.New("invalid type correction")

// PlanType returns the entries that give an item another type from an instant
// on. Every entry repeats all details, so later edits that still carry the
// type in force at that instant are corrected too. An edit that changed the
// type itself stays, and so does everything after it.
func (p Projection) PlanType(c gear.AccountCatalog, t Target, key string, at time.Time) ([]PlannedChange, error) {
	from := p.IdentityAt(t, at)
	if from == nil || key == "" {
		return nil, errInvalidType
	}
	was := from.TypeKey
	if was == key {
		return nil, nil
	}
	first, err := p.retyped(c, t, from.IdentityInput, key)
	if err != nil {
		return nil, err
	}
	out := []PlannedChange{{Kind: "edit", At: at.UTC(), PartID: t.ID, Data: first}}
	for _, op := range p.Operations {
		if op.Target != t || !op.At.After(at) {
			continue
		}
		e := p.journal.effects[op.ID]
		// A declaration states what the item has always been and yields to an
		// earlier edit.
		if e.Identity == nil || op.Kind == "create" || op.Kind == "approve" {
			continue
		}
		if op.Kind != "edit" || e.Identity.TypeKey != was {
			break
		}
		data, err := p.retyped(c, t, e.Identity.IdentityInput, key)
		if err != nil {
			return nil, err
		}
		out = append(out, PlannedChange{Kind: "edit", At: op.At, PartID: t.ID, Data: data, Supersedes: op.ID})
	}
	return out, nil
}

// retyped keeps the details that also apply to the new type. The usual sports
// of the old type give way to those of the new one. Other sports stay, and an
// item without sports stays without.
func (p Projection) retyped(c gear.AccountCatalog, t Target, input IdentityInput, key string) (json.RawMessage, error) {
	was := input.TypeKey
	input.TypeKey, input.ApproveProposal = key, false
	c = p.WithRecorded(c, t, input)
	r := c.WorkshopCatalog()
	d := baseDefinition(r, t, key, "")
	if len(d.TypePath) == 0 {
		return nil, errInvalidType
	}
	input.Attributes = maps.Clone(input.Attributes)
	validate := c.ValidateComponentAttributes
	if t.Kind == GearTarget {
		validate = c.ValidateGearAttributes
	}
	for range len(input.Attributes) {
		problem := validate(key, input.Attributes)
		if problem == nil {
			break
		}
		delete(input.Attributes, problem.Field)
	}
	input.TemplateKey = p.retypedLayout(r, d, input.TemplateKey)
	if t.Kind == GearTarget {
		input.Scope, input.SubType = "", ""
		if usual, err := gear.ComputeApplicableSportPredicates(was, input.Modifiers); err != nil ||
			len(input.ApplicableSportPredicates) > 0 && reflect.DeepEqual(input.ApplicableSportPredicates, usual) {
			input.ApplicableSportPredicates = nil
		}
	} else {
		if !d.allowsScope(input.Scope) {
			input.Scope = ""
		}
		if !d.allowsScope(r.GearTypes[input.PresetGearTypeKey].Scope) {
			input.PresetGearTypeKey = ""
		}
	}
	return json.Marshal(struct {
		Identity IdentityInput `json:"identity"`
	}{input})
}

// retypedLayout keeps a layout that still applies. Otherwise the catalog's
// only layout for the type takes its place, except for an item that holds
// parts outside any layout, whose positions it would question.
func (p Projection) retypedLayout(r catalog.Registry, d AssemblyDefinition, key string) string {
	if t, ok := r.Templates[key]; ok {
		if d.accepts(r, t) {
			return key
		}
	} else if d.Target.Kind == GearTarget || slices.ContainsFunc(p.Timeline.Direct, func(s DirectSpan) bool { return s.ParentID == d.Target.ID }) {
		return ""
	}
	t, _ := catalogLayout(r, d)
	return t.Key
}
