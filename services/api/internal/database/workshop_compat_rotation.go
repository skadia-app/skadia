package database

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// rotationLimit reads the one swap interval of a request from the columns
// that can state it.
func rotationLimit(metric *string, value, km, hm *float64) (*workshop.RotationInterval, error) {
	interval, err := workshop.LegacyInterval{Metric: workshop.Metric(trimmedValue(metric)), Value: value, KM: km, HM: hm}.Decode()
	if err != nil {
		return nil, workshopConflict(WorkshopConflictLimit)
	}
	return interval, nil
}

func (d *workshopDraft) rotation(gearID string, change workshop.RotationChange) error {
	return d.addData("rotation", workshopGear(gearID), d.at, "", map[string]any{"rotation": change})
}

// rotationPosition is where parts take turns on the gear: its only position
// for a rotation, or the one of them a member is mounted at.
func (d *workshopDraft) rotationPosition(gearID string, members []string) (string, error) {
	gear := workshopGear(gearID)
	positions := workshop.RotationPositions(d.s.catalog.WorkshopCatalog(), d.s.projection.DefinitionAt(gear, d.at))
	if len(positions) > 1 {
		used := map[string]bool{}
		for _, id := range members {
			if now, ok := d.place(id); ok && now.GearID == gearID {
				used[now.Slot] = true
			}
		}
		positions = slices.DeleteFunc(positions, func(slot string) bool { return !used[slot] })
	}
	if len(positions) != 1 || slices.ContainsFunc(d.s.projection.Rotations, func(g workshop.RotationGroup) bool {
		return g.GearID == gearID && g.Position == positions[0]
	}) {
		return "", workshopConflict(WorkshopConflictMount)
	}
	return positions[0], nil
}

// createChainRotationDerived records a rotation of the parts in the stated
// order. It changes no mount.
func (db *DB) createChainRotationDerived(ctx context.Context, userID, gearID string, create *ChainRotationGroupCreate) (*model.ChainRotationGroup, error) {
	return db.workshopWriter(userID).CreateChainRotation(ctx, gearID, create)
}

func (w *WorkshopWriter) CreateChainRotation(ctx context.Context, gearID string, create *ChainRotationGroupCreate) (*model.ChainRotationGroup, error) {
	if err := checkRotationMetric(create.SwapIntervalMetricKey); err != nil {
		return nil, err
	}
	interval, err := rotationLimit(create.SwapIntervalMetricKey, create.SwapIntervalValue, create.SwapIntervalKM, create.SwapIntervalHM)
	if err != nil {
		return nil, err
	}
	result, err := w.draft(ctx, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		if _, err := d.s.resolve(workshop.GearTarget, gearID); err != nil {
			return ErrGearNotFound
		}
		seen := map[string]bool{}
		for _, id := range create.ComponentIDs {
			if _, err := d.s.resolve(workshop.PartTarget, id); err != nil || seen[id] {
				return ErrComponentNotFound
			}
			seen[id] = true
		}
		position, err := d.rotationPosition(gearID, create.ComponentIDs)
		if err != nil {
			return err
		}
		return d.rotation(gearID, workshop.RotationChange{Kind: workshop.CreateRotation, Group: workshop.RotationGroup{
			GearID: gearID, Position: position, Name: strings.TrimSpace(create.Name), MemberIDs: create.ComponentIDs, Order: create.ComponentIDs, Interval: interval,
		}})
	})
	if err != nil {
		return nil, err
	}
	if w.tx != nil {
		return &model.ChainRotationGroup{ID: result.OperationIDs[0]}, nil
	}
	return w.db.chainRotation(ctx, w.owner, gearID, result.OperationIDs[0])
}

func (d *workshopDraft) rotationGroup(id string) (workshop.RotationGroup, error) {
	i := slices.IndexFunc(d.s.projection.Rotations, func(g workshop.RotationGroup) bool { return g.ID == id })
	if i < 0 {
		return workshop.RotationGroup{}, ErrChainRotationNotFound
	}
	return d.s.projection.Rotations[i], nil
}

// updateChainRotationDerived records a new name or swap interval.
func (db *DB) updateChainRotationDerived(ctx context.Context, userID, groupID string, name *string, interval *workshop.RotationInterval) error {
	_, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		recorded, err := d.rotationGroup(groupID)
		if err != nil {
			return err
		}
		group := recorded
		setTrimmed(&group.Name, name)
		group.Interval = interval
		if reflect.DeepEqual(group, recorded) {
			return nil
		}
		// The entry that created the group states when that was.
		group.CreatedAt = time.Time{}
		return d.rotation(group.GearID, workshop.RotationChange{Kind: workshop.SetRotation, Group: group})
	})
	return err
}

// deleteChainRotationDerived dissolves a rotation. Its parts stay where they
// are.
func (db *DB) deleteChainRotationDerived(ctx context.Context, userID, groupID string) error {
	_, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		group, err := d.rotationGroup(groupID)
		if err != nil {
			return err
		}
		return d.rotation(group.GearID, workshop.RotationChange{Kind: workshop.DissolveRotation, Group: workshop.RotationGroup{ID: group.ID, Legacy: group.Legacy}})
	})
	return err
}
