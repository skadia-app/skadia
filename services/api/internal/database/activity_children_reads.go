package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetOwnedChildActivities reads the visible parent, child titles and fusion
// metadata under one account binding and one read-only snapshot.
func (db *DB) GetOwnedChildActivities(ctx context.Context, userID, parentID string) ([]model.Activity, error) {
	var children []model.Activity
	parentFound := false
	err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		return readOwnedActivity(ctx, parentID, func(tx pgx.Tx) error {
			parentFound = true
			var err error
			children, err = getChildActivities(ctx, tx, parentID, accountID)
			if err != nil {
				return err
			}
			return addChildFusionMetadata(ctx, tx, accountID, children)
		})(tx, accountID)
	})
	if err != nil {
		// Includes outer commit failures after the parent was found. Never
		// publish a partial response from a failed transaction.
		if parentFound {
			err = fmt.Errorf("%w: %w", ErrActivityDetailRead, err)
		}
		return nil, err
	}
	return children, nil
}

// addChildFusionMetadata sets the fusion memberships and source counts of
// children.
func addChildFusionMetadata(ctx context.Context, tx pgx.Tx, accountID string, children []model.Activity) error {
	if len(children) == 0 {
		return nil
	}
	childIDs := make([]string, len(children))
	for i := range children {
		childIDs[i] = children[i].ID
	}
	memberships, counts, err := getFusionMembershipsForActivities(ctx, tx, childIDs, accountID)
	if err != nil {
		return err
	}
	for i := range children {
		child := &children[i]
		for _, membership := range memberships[child.ID] {
			child.FusionMemberships = append(child.FusionMemberships, model.FusionMembershipResponse{
				SourceID: membership.SourceID,
				FieldKey: membership.FieldKey,
			})
		}
		child.FusionSourceCount = counts[child.ID]
	}
	return nil
}
