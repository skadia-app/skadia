package database

import (
	"context"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (db *DB) ownedComponent(ctx context.Context, userID, id string) (*model.GearComponent, error) {
	c, err := scanComponent(db.Pool.QueryRow(ctx, `SELECT `+componentSelectCols+` FROM gear_components WHERE user_id=$1 AND id=$2`, userID, id))
	if err != nil {
		return nil, fmt.Errorf("read component: %w", err)
	}
	return c, nil
}

// createPart registers a part and mounts it on the gear, or on the part of
// the gear it names as its parent.
func (d *workshopDraft) createPart(ref string, c model.GearComponentInput, gearID string, at time.Time) error {
	part, definition, err := d.registerPart(ref, c, at)
	if err != nil {
		return err
	}
	place := workshop.Move{PartID: ref, GearID: gearID, Slot: trimmedValue(c.SlotKey)}
	if parent := trimmedValue(c.ParentComponentID); parent != "" {
		if d.s.projection.Lifecycle.At(workshopPart(parent), at).GearID != gearID {
			return workshopConflict(WorkshopConflictMount)
		}
		place.GearID, place.ParentID = "", parent
	}
	if place, err = d.settled(place, definition, at, ""); err != nil {
		return err
	}
	return d.add(workshopMoveChange(part, at, 0, place))
}

// registerPart adds a part the workshop does not know yet, without a place.
func (d *workshopDraft) registerPart(ref string, c model.GearComponentInput, at time.Time) (WorkshopRef, workshop.AssemblyDefinition, error) {
	part := WorkshopRef{Kind: workshop.PartTarget, LocalRef: ref}
	identity, err := componentCreateIdentity(c)
	if err != nil {
		return part, workshop.AssemblyDefinition{}, err
	}
	if err := d.add(workshopIdentityChange("create", part, at, 0, identity)); err != nil {
		return part, workshop.AssemblyDefinition{}, err
	}
	resolved, err := workshop.ResolveIdentity(d.s.catalog, workshopPart(ref), identity)
	if err != nil {
		return part, workshop.AssemblyDefinition{}, invalidWorkshop(WorkshopInvalidIdentity, err)
	}
	return part, resolved.Definition, nil
}
