package database

import (
	"context"
	"encoding/json"
	"reflect"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A reference never shadows a persisted UUID. Nested fields such as
// parentId and gearId may use the name of an earlier declaration.
var localWorkshopName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

type workshopReferences map[string]workshop.Target

func (refs workshopReferences) resolve(s *workshopSnapshot, kind, id string) (string, error) {
	if ref, ok := refs[id]; ok {
		if ref.Kind != kind {
			return "", ErrWorkshopTarget
		}
		id = ref.ID
	}
	return s.resolve(kind, id)
}

func (s *workshopSnapshot) register(ctx context.Context, tx pgx.Tx, refs workshopReferences, ref WorkshopRef, op *workshop.Operation) error {
	var body struct {
		SkipAttributeDefaults bool                     `json:"skipAttributeDefaults,omitempty"`
		SourceGearID          string                   `json:"sourceGearId"`
		Anchor                *workshop.ActivityAnchor `json:"anchor,omitempty"`
		Identity              workshop.IdentityInput   `json:"identity"`
	}
	if workshop.DecodeStrict(op.Data, &body) != nil || (op.Kind != "edit" && op.Supersedes != "") || body.Identity.ApproveProposal != (op.Kind == "approve") {
		return invalidWorkshop(WorkshopInvalidData, nil)
	}
	if body.SkipAttributeDefaults && (op.Kind != "create" || body.SourceGearID != "") {
		return invalidWorkshop(WorkshopInvalidData, nil)
	}
	if op.Kind == "create" {
		if ref.ID != "" || !localWorkshopName.MatchString(ref.LocalRef) || refs[ref.LocalRef].ID != "" {
			return invalidWorkshop(WorkshopInvalidRequest, nil)
		}
		if _, err := uuid.Parse(ref.LocalRef); err == nil {
			return invalidWorkshop(WorkshopInvalidRequest, nil)
		}
		op.Target.ID = uuid.NewSHA1(uuid.MustParse(op.ID), []byte("inventory:"+ref.LocalRef)).String()
		if ref.createID != "" {
			op.Target.ID = ref.createID
		}
		refs[ref.LocalRef] = op.Target
	} else if op.Kind == "edit" {
		id, err := refs.resolve(s, op.Target.Kind, op.Target.ID)
		if err != nil {
			return err
		}
		op.Target.ID = id
	} else if ref.LocalRef != "" || s.byTarget[op.Target].Review != workshop.ReviewPending {
		return ErrWorkshopTarget
	}
	if body.SourceGearID != "" {
		if op.Kind != "create" || op.Target.Kind != workshop.PartTarget || !reflect.DeepEqual(body.Identity, workshop.IdentityInput{}) {
			return invalidWorkshop(WorkshopInvalidData, nil)
		}
		if _, err := s.resolve(workshop.GearTarget, body.SourceGearID); err != nil {
			return err
		}
		original, err := workshopConversionIdentityInput(ctx, tx, s.owner, body.SourceGearID)
		if err != nil {
			return err
		}
		body.Identity = original
		if s.seeds == nil {
			s.seeds = map[string]string{}
		}
		s.seeds[op.Target.ID] = body.SourceGearID
	}
	catalog := s.catalog
	// A template can explicitly omit a suggested value. The submitted
	// fields are then the complete selection, just as on an edit.
	if op.Kind == "edit" || body.SourceGearID != "" || body.SkipAttributeDefaults {
		catalog.ComponentAttributeDefaults = nil
		catalog.GearAttributeDefaults = nil
	}
	if op.Kind == "edit" {
		catalog = s.projection.WithRecorded(catalog, op.Target, body.Identity)
	}
	identity, err := resolveWorkshopIdentity(ctx, tx, s.owner, catalog, op.Target, body.Identity)
	if err != nil {
		var ok bool
		if op.Kind == "edit" {
			identity, ok = preserveRecordedIdentityForTextEdit(s.projection.Identities[op.Target], body.Identity)
		}
		if !ok {
			return err
		}
	}
	op.Data, err = json.Marshal(workshop.Effects{Identity: &identity, Anchor: body.Anchor})
	if err != nil {
		return err
	}
	if op.Kind == "edit" {
		return nil
	}
	item := WorkshopItem{Target: op.Target, Name: identity.Name, Brand: identity.Brand, Model: identity.Model, TypeKey: identity.TypeKey, Scope: identity.Scope,
		Review: workshop.ReviewNone, Attributes: identity.Attributes}
	if op.Kind == "approve" {
		item.Review = workshop.ReviewConfirmed
		item.Number = s.byTarget[op.Target].Number
		for i := range s.items {
			if s.items[i].Target == op.Target {
				s.items[i] = item
				break
			}
		}
	} else {
		s.items = append(s.items, item)
	}
	s.byTarget[op.Target] = item
	s.registrations = append(s.registrations, identity)
	return nil
}

// preserveRecordedIdentityForTextEdit keeps text-only edits (name, brand,
// model, notes) working on an item whose recorded details no longer pass
// current schema validation. Any other change keeps the validation error.
// It compares with the latest recorded details, so a correction of an earlier
// entry with a different type or details keeps that error too.
func preserveRecordedIdentityForTextEdit(current *workshop.Identity, edited workshop.IdentityInput) (workshop.Identity, bool) {
	if current == nil {
		return workshop.Identity{}, false
	}
	name := strings.TrimSpace(edited.Name)
	if name == "" {
		return workshop.Identity{}, false
	}
	recordedCmp := current.IdentityInput
	recordedCmp.ApproveProposal = false
	recordedCmp.Name, recordedCmp.Brand, recordedCmp.Model, recordedCmp.Notes = "", "", "", ""
	editedCmp := edited
	editedCmp.ApproveProposal = false
	editedCmp.Name, editedCmp.Brand, editedCmp.Model, editedCmp.Notes = "", "", "", ""
	if !jsonValuesEqual(recordedCmp, editedCmp) {
		return workshop.Identity{}, false
	}
	raw, err := json.Marshal(*current)
	if err != nil {
		return workshop.Identity{}, false
	}
	var copyIdentity workshop.Identity
	if err := json.Unmarshal(raw, &copyIdentity); err != nil {
		return workshop.Identity{}, false
	}
	copyIdentity.ApproveProposal = false
	// Only an approval may name a presumed gear.
	copyIdentity.PresumedGearID = ""
	copyIdentity.Name = name
	copyIdentity.Brand = edited.Brand
	copyIdentity.Model = edited.Model
	copyIdentity.Notes = edited.Notes
	return copyIdentity, true
}

// Imported evidence and activity anchors are checked against the owner's
// records after resolving the request's local equipment references.
func (s *workshopSnapshot) changeMapper(refs workshopReferences) workshop.ReferenceMapper {
	return func(kind, id string) (string, error) {
		switch kind {
		case workshop.GearOrigin:
			if _, merged := s.projection.Merges[workshopGear(id)]; merged {
				return id, nil
			}
			return s.resolve(workshop.GearTarget, id)
		case "chain_rotation_groups", "chain_rotation_members", "gear_service_intervals", "gear_service_events", "gear_documents", "gear_components", "activity":
			if _, err := uuid.Parse(id); err != nil {
				return "", ErrWorkshopTarget
			}
			return id, nil
		}
		return refs.resolve(s, kind, id)
	}
}
