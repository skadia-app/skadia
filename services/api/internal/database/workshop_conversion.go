package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A client can choose the destination and reconcile conflicts. Assignments,
// receipts and the source type are read again under the confirmation lock.
func (s *workshopSnapshot) conversionInput(op workshop.Operation, refs workshopReferences) (workshop.ConversionInput, error) {
	var input struct {
		Conversion workshop.ConversionInput `json:"conversion"`
	}
	if op.Target.Kind != workshop.GearTarget || op.Supersedes != "" || workshop.DecodeStrict(op.Data, &input) != nil {
		return input.Conversion, invalidWorkshop(WorkshopInvalidData, nil)
	}
	v := workshop.Conversion{ConversionInput: input.Conversion}
	err := v.Remap(func(kind, id string) (string, error) {
		if kind == workshop.GearTarget || kind == workshop.PartTarget {
			return refs.resolve(s, kind, id)
		}
		// Other IDs must match the paired source evidence in planWorkshopConversion.
		return id, nil
	})
	return v.ConversionInput, err
}

// Resolve declarations and every proposed mount before comparing the current
// evidence. Only a complete set of decisions can produce a new projection.
func (s *workshopSnapshot) planConversions(ctx context.Context, tx pgx.Tx, preview *WorkshopPreview, inputs map[string]workshop.ConversionInput, p workshop.Projection, prior workshopUsage) (workshop.Projection, error) {
	proposed, err := s.usage(p)
	if err != nil {
		return p, err
	}
	seen := map[string]bool{}
	blocked := false
	for i := range preview.Operations {
		op := &preview.Operations[i]
		input, ok := inputs[op.ID]
		if !ok {
			continue
		}
		if seen[op.Target.ID] {
			return p, invalidWorkshop(WorkshopInvalidData, nil)
		}
		seen[op.Target.ID] = true
		if input.Action == "convert" {
			if s.seeds[input.PartID] != op.Target.ID {
				return p, invalidWorkshop(WorkshopInvalidData, nil)
			}
			delete(s.seeds, input.PartID)
		}
		v, issues, err := planWorkshopConversion(ctx, tx, s, s.catalog, op.Target, input, p, p.Services.ConversionEvents(p.Costs), prior, proposed)
		if err != nil {
			return p, err
		}
		if len(issues) > 0 {
			preview.Issues = append(preview.Issues, issues...)
			blocked = true
		}
		e := workshop.Effects{Conversion: &v}
		if v.Action == "keep" {
			old := p.Identities[op.Target]
			if old == nil {
				return p, ErrWorkshopTarget
			}
			meta := old.IdentityInput
			meta.TypeKey, meta.Scope, meta.TemplateKey, meta.ApproveProposal = v.TypeKey, v.Scope, "", false
			c := s.catalog
			c.GearAttributeDefaults = nil
			identity, err := workshop.ResolveIdentity(c, op.Target, meta)
			if err != nil {
				return p, invalidWorkshop(WorkshopInvalidIdentity, err)
			}
			e.Identity = &identity
		}
		op.Data, err = json.Marshal(e)
		if err != nil {
			return p, err
		}
		s.conversions = append(s.conversions, v)
	}
	if len(s.seeds) > 0 {
		return p, invalidWorkshop(WorkshopInvalidData, nil)
	}
	if blocked {
		return p, nil
	}
	after, err := workshop.Replay(slices.Concat(s.history, preview.Operations))
	if _, ok := errors.AsType[*workshop.DependentOperationError](err); ok {
		return p, err
	}
	if err != nil {
		return p, s.contradictsHistory(err)
	}
	return after, nil
}
