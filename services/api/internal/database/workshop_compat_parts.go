package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// componentOwner returns the account a part belongs to and whether it is a
// proposal awaiting review, which has no entries in the workshop journal.
func (db *DB) componentOwner(ctx context.Context, id string) (owner string, proposed bool, err error) {
	var review string
	err = db.Pool.QueryRow(ctx, `SELECT user_id::text,review_status FROM gear_components WHERE id=$1`, id).Scan(&owner, &review)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrComponentNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("read component owner: %w", err)
	}
	return owner, !workshop.Confirmed(review), nil
}

// componentDerived commits the changes build adds for one part.
func (db *DB) componentDerived(ctx context.Context, userID string, build func(*workshopDraft) error) error {
	_, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error { return build(d) })
	if errors.Is(err, ErrWorkshopTarget) {
		return ErrComponentNotFound
	}
	return err
}

// removeComponentDerived takes the part off into storage. Like the older
// endpoint it does not know a retired part.
func (db *DB) removeComponentDerived(ctx context.Context, userID, id string) error {
	part := workshopPart(id)
	return db.componentDerived(ctx, userID, func(d *workshopDraft) error {
		if d.state(part) == workshop.StatusRetired {
			return ErrComponentNotFound
		}
		return d.status(part, workshop.StatusStored, d.at)
	})
}

// transferComponentDerived mounts the part on another gear from now on. It
// keeps its position unless the gear has only one other for it.
func (db *DB) transferComponentDerived(ctx context.Context, userID, id, toGearID string) error {
	part := workshopPart(id)
	return db.componentDerived(ctx, userID, func(d *workshopDraft) error {
		for _, t := range []workshop.Target{part, workshopGear(toGearID)} {
			if _, err := d.s.resolve(t.Kind, t.ID); err != nil {
				return err
			}
		}
		if state := d.state(part); state == workshop.StatusRetired || state == workshop.StatusConsumed {
			return workshopConflict(WorkshopConflictHistory)
		}
		now, _ := d.place(id)
		if now.GearID == toGearID {
			return nil
		}
		return d.mount(workshop.Move{PartID: id, GearID: toGearID, Slot: now.Slot}, d.at)
	})
}

// moveComponentProposal names another gear in a proposal awaiting review.
func (db *DB) moveComponentProposal(ctx context.Context, userID, id, toGearID string) error {
	tag, err := db.Pool.Exec(ctx, `UPDATE gear_components SET gear_id=$3 WHERE user_id=$1 AND id=$2 AND review_status='pending_review'`, userID, id, toGearID)
	if err != nil {
		return fmt.Errorf("move component proposal: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrComponentNotFound
	}
	return nil
}

// deleteComponentDerived ends the use of a part. What it recorded, its
// service, costs and photos belong to the history and stay.
func (db *DB) deleteComponentDerived(ctx context.Context, userID, id string) error {
	return db.componentDerived(ctx, userID, func(d *workshopDraft) error {
		return d.status(workshopPart(id), workshop.StatusRetired, d.at)
	})
}

// swapComponentDerived registers the new part, mounts it in place of the old
// one and retires that, all at the time of the swap.
func (db *DB) swapComponentDerived(ctx context.Context, userID, gearID, slotKey, oldID string, create *model.GearComponentCreate, when, reason string) (*SwapComponentResult, error) {
	move := 0
	result, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		at, place, err := d.swapPlace(gearID, trimmedValue(create.ParentComponentID), slotKey, oldID, when)
		if err != nil {
			return err
		}
		part, definition, err := d.registerPart("part", componentInput(create), at)
		if err != nil {
			return err
		}
		place.PartID = part.LocalRef
		if place, err = d.settled(place, definition, at, oldID); err != nil {
			return err
		}
		moves := []workshop.Move{place}
		if oldID != "" {
			moves = append([]workshop.Move{{PartID: oldID}}, moves...)
		}
		move = len(d.changes)
		if err := d.addNoted("move", part, at, map[string]any{"moves": moves}, reason); err != nil || oldID == "" {
			return err
		}
		return d.addNoted("status", WorkshopRef{Kind: workshop.PartTarget, ID: oldID}, at, map[string]any{"state": workshop.StatusRetired}, reason)
	})
	if err != nil {
		return nil, err
	}
	out := &SwapComponentResult{NewComponentID: result.References["part"].ID, SwapEventID: result.OperationIDs[move]}
	if oldID != "" {
		out.RetiredComponentID = &oldID
	}
	return out, nil
}

// swapPlace returns when and where the new part of a swap goes: to the place
// of the old one, or else to the stated position on the gear.
func (d *workshopDraft) swapPlace(gearID, parentID, slotKey, oldID, when string) (time.Time, workshop.Move, error) {
	gear, place := workshopGear(gearID), workshop.Move{GearID: gearID, Slot: slotKey}
	if _, err := d.s.resolve(gear.Kind, gear.ID); err != nil {
		return d.at, place, err
	}
	at, err := d.statedTime(when)
	if err != nil {
		return at, place, err
	}
	if parentID != "" {
		if d.s.projection.Lifecycle.At(workshopPart(parentID), d.at).GearID != gearID {
			return at, place, workshopConflict(WorkshopConflictMount)
		}
		place.GearID, place.ParentID = "", parentID
	}
	if oldID == "" {
		for _, c := range d.s.projection.Statuses {
			if c.Target == gear {
				// The history of the gear begins with its first status.
				at, err = d.following(at, when, c.At)
				break
			}
		}
		return at, place, err
	}
	old := workshopPart(oldID)
	if _, err := d.s.resolve(old.Kind, old.ID); err != nil {
		return at, place, err
	}
	now, mounted := d.place(oldID)
	if !mounted || d.s.projection.Lifecycle.At(old, d.at).GearID != gearID {
		return at, place, ErrWorkshopTarget
	}
	if at, err = d.statusTime(old, workshop.StatusRetired, when); err != nil {
		return at, place, err
	}
	if at, err = d.following(at, when, now.Start); err != nil {
		return at, place, err
	}
	parent := gear
	if now.ParentID != "" {
		parent = workshopPart(now.ParentID)
	}
	elsewhere := now.Slot != "" && now.Slot != slotKey &&
		workshop.KnowsPosition(d.s.catalog.WorkshopCatalog(), d.s.projection.DefinitionAt(parent, at), slotKey)
	if elsewhere || parentID != "" && parentID != now.ParentID {
		// The request names one place and the old part has another.
		return at, place, workshopConflict(WorkshopConflictMount)
	}
	place.GearID, place.ParentID = now.GearID, now.ParentID
	if now.Slot != "" {
		place.Slot = now.Slot
	}
	return at, place, nil
}
