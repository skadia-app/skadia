package database

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Use the same snapshot to choose the reader and to load its evidence.
// An account still using the original editor has none and retains the
// original response.
func takenOverEvidence(ctx context.Context, tx pgx.Tx, owner string) (*workshopSnapshot, error) {
	if active, err := workshopActive(ctx, tx, owner); err != nil || !active {
		return nil, err
	}
	return loadWorkshopEvidence(ctx, tx, owner)
}

func currentWorkshop(ctx context.Context, tx pgx.Tx, owner string) (*workshopSelection, error) {
	s, err := takenOverEvidence(ctx, tx, owner)
	if s == nil || err != nil {
		return nil, err
	}
	usage, err := s.usage(s.projection)
	if err != nil {
		return nil, err
	}
	x := s.selection(usage, &WorkshopView{Now: time.Now().UTC()})
	if err = x.today(); err != nil {
		return nil, err
	}
	return x, nil
}

// WorkshopChainRotation returns the only rotation of the gear, if it has one.
func (db *DB) WorkshopChainRotation(ctx context.Context, owner, gearID string) (*model.ChainRotationGroup, error) {
	return db.chainRotation(ctx, owner, gearID, "")
}

// chainRotation returns the rotation of the gear, or the one named by its ID
// among several.
func (db *DB) chainRotation(ctx context.Context, owner, gearID, groupID string) (group *model.ChainRotationGroup, err error) {
	err = withMaintenanceReader(ctx, db.Pool, owner, func(tx pgx.Tx) error {
		x, err := currentWorkshop(ctx, tx, owner)
		if err != nil {
			return err
		}
		if x == nil {
			group, err = readChainRotation(ctx, tx, gearID)
		} else {
			views := x.v.Rotations
			if groupID != "" {
				views = slices.DeleteFunc(slices.Clone(views), func(v workshop.RotationView) bool { return v.ID != groupID })
			}
			group, err = x.legacyRotation(gearID, views)
		}
		return err
	})
	return group, err
}
