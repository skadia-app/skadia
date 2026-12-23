package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ChildActivityReads includes optional fusion metadata only when both batch
// queries succeed. FusionError describes a recovered optional lookup failure.
type ChildActivityReads struct {
	Children    []model.Activity
	FusionError error
}

// GetOwnedChildActivities reads the visible parent, child titles and fusion
// metadata under one account binding and one read-only snapshot.
func (db *DB) GetOwnedChildActivities(ctx context.Context, userID, parentID string) (ChildActivityReads, error) {
	var result ChildActivityReads
	parentFound := false
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := db.withRequestTxOptions(ctx, userID, opts, "", func(tx pgx.Tx, accountID string) error {
		return readOwnedActivity(ctx, parentID, func(tx pgx.Tx) error {
			parentFound = true
			var err error
			result.Children, err = getChildActivities(ctx, tx, parentID, accountID)
			if err != nil {
				return err
			}
			return readChildFusionMetadata(ctx, tx, accountID, &result)
		})(tx, accountID)
	})
	if err != nil {
		// Includes outer commit failures after the parent was found. Never
		// publish a partial response from a failed transaction.
		if parentFound {
			err = fmt.Errorf("%w: %w", ErrActivityDetailRead, err)
		}
		return ChildActivityReads{}, err
	}
	return result, nil
}

func readChildFusionMetadata(ctx context.Context, tx pgx.Tx, accountID string, result *ChildActivityReads) error {
	if len(result.Children) == 0 {
		return nil
	}
	childIDs := make([]string, len(result.Children))
	for i := range result.Children {
		childIDs[i] = result.Children[i].ID
	}
	var memberships map[string][]FusionMembership
	var counts map[string]int
	var err error
	result.FusionError, err = RunOptionalStep(ctx, tx, func(sp pgx.Tx) error {
		var readErr error
		memberships, counts, readErr = getFusionMembershipsForActivities(ctx, sp, childIDs, accountID)
		return readErr
	})
	if err != nil || result.FusionError != nil {
		return err
	}
	// Assign only after both queries and the savepoint release succeed, so
	// a failed count query cannot expose a half-populated metadata response.
	for i := range result.Children {
		child := &result.Children[i]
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
