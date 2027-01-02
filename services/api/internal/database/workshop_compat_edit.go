package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// updateGearDerived records the changed details of the gear, its retirement
// and its list of parts. It returns nil for gear the workshop does not keep.
func (db *DB) updateGearDerived(ctx context.Context, userID, gearID string, update *model.GearUpdate) (*model.Gear, error) {
	return db.workshopWriter(userID).UpdateGear(ctx, gearID, update)
}

func (w *WorkshopWriter) gearReview(ctx context.Context, gearID string) (string, error) {
	var review string
	err := w.tx.QueryRow(ctx, `SELECT review_status FROM gear WHERE id = $1 AND user_id = $2`, gearID, w.owner).Scan(&review)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrGearNotFound
	}
	if err != nil {
		return "", err
	}
	return review, nil
}

func (w *WorkshopWriter) UpdateGear(ctx context.Context, gearID string, update *model.GearUpdate) (*model.Gear, error) {
	// The chat also edits defaults on proposals. These have no identity
	// in the journal and must remain in the caller's transaction.
	if w.tx != nil && w.review == nil {
		review, err := w.gearReview(ctx, gearID)
		if err != nil {
			return nil, err
		}
		if !workshop.Confirmed(review) {
			return w.db.UpdateGearTx(ctx, w.tx, gearID, update)
		}
	}
	_, err := w.draft(ctx, func(ctx context.Context, tx pgx.Tx, d *workshopDraft) error {
		return d.updateGear(ctx, tx, gearID, update)
	})
	if errors.Is(err, ErrWorkshopTarget) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ownedGearOn(ctx, w.reader(), w.owner, gearID)
}

func (d *workshopDraft) updateGear(ctx context.Context, tx pgx.Tx, gearID string, u *model.GearUpdate) error {
	gear := workshopGear(gearID)
	if _, err := d.s.resolve(gear.Kind, gear.ID); err != nil {
		return err
	}
	if err := d.edit(gear, trimmedValue(u.Type), func(i *workshop.IdentityInput) {
		setTrimmed(&i.Name, u.Name)
		setTrimmed(&i.SubType, u.SubType)
		setTrimmed(&i.Brand, u.Brand)
		setTrimmed(&i.Model, u.Model)
		setTrimmed(&i.PurchasedAt, u.PurchasedAt)
		setTrimmed(&i.Notes, u.Notes)
		if scope := trimmedValue(u.Scope); scope != "" {
			i.Scope = scope
		}
		if u.WeightG != nil {
			i.WeightG = u.WeightG
		}
		if u.Modifiers != nil {
			i.Modifiers = u.Modifiers
		}
		if u.Attributes != nil {
			// Equipment states its serial number among the attributes.
			i.Attributes, i.SerialNumber = u.Attributes, ""
		}
		switch {
		case u.ApplicableSportPredicates != nil:
			i.ApplicableSportPredicates = *u.ApplicableSportPredicates
		case u.DefaultSportPredicates != nil:
			i.ApplicableSportPredicates = *u.DefaultSportPredicates
		}
	}); err != nil {
		return err
	}
	if err := d.gearRetirement(gear, u.IsRetired, trimmedValue(u.RetiredAt)); err != nil {
		return err
	}
	if u.Components == nil {
		return nil
	}
	return d.applyComponents(ctx, tx, gearID, *u.Components)
}

func setTrimmed(dst *string, value *string) {
	if value != nil {
		*dst = strings.TrimSpace(*value)
	}
}

// gearRetirement records what a request states about the retirement of the
// gear: that it is retired or not, and since which day.
func (d *workshopDraft) gearRetirement(gear workshop.Target, retired *bool, day string) error {
	isRetired := d.state(gear) == workshop.StatusRetired
	switch {
	case retired != nil && !*retired:
		if !isRetired {
			return nil
		}
		return d.status(gear, workshop.StatusActive, d.at)
	case !isRetired && retired != nil:
		at, err := d.statusTime(gear, workshop.StatusRetired, day)
		if err != nil {
			return err
		}
		return d.status(gear, workshop.StatusRetired, at)
	case day == "":
		return nil
	case !isRetired:
		// A retirement date alone does not say that the gear is retired.
		return workshopConflict(WorkshopConflictHistory)
	}
	return d.moveRetirement(gear, day)
}

// moveRetirement corrects the day of the recorded retirement.
func (d *workshopDraft) moveRetirement(gear workshop.Target, day string) error {
	at, err := workshopInstantIn(d.s.zone, day)
	if err != nil {
		return err
	}
	zone, err := workshop.LoadZone(d.s.zone)
	if err != nil {
		return err
	}
	var recorded workshop.StatusChange
	for _, c := range d.s.projection.Statuses {
		if c.Target == gear && compareStatus(c, recorded) > 0 {
			recorded = c
		}
	}
	if recorded.At.In(zone).Format(time.DateOnly) == at.In(zone).Format(time.DateOnly) {
		return nil
	}
	if at, err = d.statusTime(gear, workshop.StatusRetired, day); err != nil {
		return err
	}
	for _, op := range d.s.projection.Operations {
		if op.Target == gear && op.Kind == "status" && op.At.Equal(recorded.At) && op.Order == recorded.Order {
			return d.addData("status", gear, at, op.ID, map[string]string{"state": workshop.StatusRetired})
		}
	}
	// The older records state the retirement; only a review can redate it.
	return workshopConflict(WorkshopConflictHistory)
}

func compareStatus(a, b workshop.StatusChange) int {
	if c := a.At.Compare(b.At); c != 0 {
		return c
	}
	return int(a.Order - b.Order)
}

// componentFields are the details an older request states about a part. A
// nil field stays as recorded.
type componentFields struct {
	name, typeKey, brand, model, notes, purchaseDate, serialNumber, presetGearTypeKey *string

	purchasePrice *float64
	weightG       *int
	isRetired     *bool
}

// updateComponentDerived records the changed details of a part. It returns
// nil for a part the workshop does not keep.
func (db *DB) updateComponentDerived(ctx context.Context, userID, id string, f componentFields) (*model.GearComponent, error) {
	part := workshopPart(id)
	_, err := db.commitWorkshopDraft(ctx, userID, func(ctx context.Context, tx pgx.Tx, d *workshopDraft) error {
		if err := checkRecordedPrice(ctx, tx, part, f.purchasePrice); err != nil {
			return err
		}
		if err := d.edit(part, d.partType(f.typeKey), f.apply); err != nil {
			return err
		}
		retired := d.state(part) == workshop.StatusRetired
		switch {
		case f.isRetired == nil || *f.isRetired == retired:
			return nil
		case retired:
			return d.status(part, workshop.StatusStored, d.at)
		}
		return d.status(part, workshop.StatusRetired, d.at)
	})
	if errors.Is(err, ErrWorkshopTarget) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return db.ownedComponent(ctx, userID, id)
}

func (f componentFields) apply(i *workshop.IdentityInput) {
	setTrimmed(&i.Name, f.name)
	setTrimmed(&i.Brand, f.brand)
	setTrimmed(&i.Model, f.model)
	setTrimmed(&i.Notes, f.notes)
	setTrimmed(&i.PurchasedAt, f.purchaseDate)
	setTrimmed(&i.PresetGearTypeKey, f.presetGearTypeKey)
	if f.weightG != nil {
		i.WeightG = f.weightG
	}
	if f.serialNumber != nil {
		// The submitted number replaces one recorded as an attribute.
		i.SerialNumber = ""
		_ = i.NormalizeSerial()
		i.SerialNumber = strings.TrimSpace(*f.serialNumber)
	}
}

// checkRecordedPrice accepts the price the older record of a part states,
// which comes back with a complete object. Any other price is a booking.
func checkRecordedPrice(ctx context.Context, q Querier, part workshop.Target, price *float64) error {
	if price == nil {
		return nil
	}
	var recorded bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear_components WHERE id=$1 AND purchase_price::float8=$2)`,
		part.ID, *price).Scan(&recorded); err != nil {
		return fmt.Errorf("read recorded price: %w", err)
	}
	if !recorded {
		return workshopConflict(WorkshopConflictCost)
	}
	return nil
}

// partType resolves a type as older requests name it, with a short key or
// the name of a type.
func (d *workshopDraft) partType(value *string) string {
	key := trimmedValue(value)
	if key == "" {
		return ""
	}
	return d.s.catalog.ComponentTypeResolver().ResolveOrKeep(key)
}

func (db *DB) ownedComponent(ctx context.Context, userID, id string) (*model.GearComponent, error) {
	return ownedComponentOn(ctx, db.Pool, userID, id)
}

func ownedComponentOn(ctx context.Context, q Querier, userID, id string) (*model.GearComponent, error) {
	c, err := scanComponent(q.QueryRow(ctx, `SELECT `+componentSelectCols+` FROM gear_components WHERE user_id=$1 AND id=$2`, userID, id))
	if err != nil {
		return nil, fmt.Errorf("read component: %w", err)
	}
	return c, nil
}

// applyComponents brings the parts on the gear to the submitted list. A part
// missing from it leaves the gear like a deleted one, a part without an ID
// is new, and the others take the submitted details and position.
func (d *workshopDraft) applyComponents(ctx context.Context, tx pgx.Tx, gearID string, desired []model.GearComponentInput) error {
	listed := map[string]model.GearComponentInput{}
	for _, item := range desired {
		if err := ValidatePurchaseDate(item.PurchaseDate); err != nil {
			return err
		}
		if item.ID != "" {
			listed[item.ID] = item
		}
	}
	for _, recorded := range d.s.items {
		if recorded.Target.Kind != workshop.PartTarget {
			continue
		}
		item, keep := listed[recorded.Target.ID]
		if recorded.proposedGear == gearID {
			// A listed proposal stays one until it is confirmed. A missing
			// one is rejected, which needs no journal entry.
			if !keep {
				if err := deleteComponentProposal(ctx, tx, d.s.owner, recorded.Target.ID); err != nil {
					return err
				}
			}
			delete(listed, recorded.Target.ID)
			continue
		}
		if !workshop.Confirmed(recorded.Review) || d.s.projection.Lifecycle.At(recorded.Target, d.at).GearID != gearID {
			continue
		}
		delete(listed, recorded.Target.ID)
		if keep {
			if err := d.applyComponent(ctx, tx, gearID, item); err != nil {
				return err
			}
		}
		if !keep || item.IsRetired != nil && *item.IsRetired {
			if err := d.status(recorded.Target, workshop.StatusRetired, d.at); err != nil {
				return err
			}
		}
	}
	if len(listed) > 0 {
		// The list names a part that is not on this gear.
		return ErrComponentNotFound
	}
	for i, item := range desired {
		if item.ID != "" {
			continue
		}
		if err := d.createPart(fmt.Sprintf("part%d", i), item, gearID, d.at); err != nil {
			return err
		}
	}
	return nil
}

// applyComponent records the submitted details and position of a part on
// the gear. An omitted position leaves the part where it is.
func (d *workshopDraft) applyComponent(ctx context.Context, tx pgx.Tx, gearID string, item model.GearComponentInput) error {
	part := workshopPart(item.ID)
	if err := checkRecordedPrice(ctx, tx, part, item.PurchasePrice); err != nil {
		return err
	}
	typeKey := &item.Type
	if trimmedValue(item.TypeKey) != "" {
		typeKey = item.TypeKey
	}
	if err := d.edit(part, d.partType(typeKey), func(i *workshop.IdentityInput) {
		i.Attributes, i.WeightG = item.Attributes, item.WeightG
		text := func(s *string) *string { return new(trimmedValue(s)) }
		componentFields{name: &item.Name, brand: text(item.Brand), model: text(item.Model), notes: text(item.Notes),
			purchaseDate: text(item.PurchaseDate), presetGearTypeKey: text(item.PresetGearTypeKey)}.apply(i)
		if serial := text(item.SerialNumber); *serial != "" {
			componentFields{serialNumber: serial}.apply(i)
		} else {
			i.SerialNumber = ""
		}
	}); err != nil {
		return err
	}
	parent, slot := trimmedValue(item.ParentComponentID), trimmedValue(item.SlotKey)
	if now, ok := d.place(item.ID); ok && (parent == "" || parent == now.ParentID) && (slot == "" || slot == now.Slot) {
		return nil
	}
	place := workshop.Move{PartID: item.ID, GearID: gearID, Slot: slot}
	if parent != "" {
		place.GearID, place.ParentID = "", parent
	}
	return d.mount(place, d.at)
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

func deleteComponentProposal(ctx context.Context, tx pgx.Tx, userID, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM gear_components WHERE user_id=$1 AND id=$2 AND review_status='pending_review'`, userID, id)
	return err
}
