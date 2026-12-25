package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Privacy zones and places and regions follow the rules for segments
// (segment_zones.go): the same locks, and the same question to the owner.

// hideTargetObjectsInAreaTx makes the visible places and regions of the user
// that touch the area private and notifies the user. The caller holds the
// zones exclusively.
func hideTargetObjectsInAreaTx(ctx context.Context, tx pgx.Tx, userID string, area []byte) (places, regions []model.TargetObjectRef, err error) {
	if err := lockOwnedTargetObjectsTx(ctx, tx, userID); err != nil {
		return nil, nil, err
	}
	places, regions, err = makeTargetObjectsPrivateTx(ctx, tx, `
		owner_user_id = $1 AND lifecycle_owner_kind = 'user' AND archived_at IS NULL AND visibility <> 'private'
		AND skadia_shape_touches(geom, NULL, ST_GeomFromEWKB($2))`, userID, area)
	if err != nil {
		return nil, nil, err
	}
	if n := len(places) + len(regions); n > 0 {
		if err := notifyHiddenByZoneTx(ctx, tx, userID, targetObjectsHiddenNotice, n); err != nil {
			return nil, nil, err
		}
	}
	return places, regions, nil
}

// showsTargetObjectMore reports whether an update shows a place or region to
// more people, to others, or in another shape.
func showsTargetObjectMore(before, after *model.TargetObject, reshaped bool) bool {
	switch {
	case after.Visibility == "private":
		return false
	case reshaped || before.Visibility == "private":
		return true
	case after.Visibility == "public":
		return before.Visibility != "public"
	default:
		return before.Visibility == "shared" && *before.AccessScopeID != *after.AccessScopeID
	}
}

// confirmTargetObjectZoneOverlapTx guards every step that shows a place or
// region to more people or changes the shape of a visible one. It runs when
// the new state is stored. If the object lies in an active privacy zone of its
// owner, this request has to confirm it; otherwise the result is
// ErrPrivacyZoneConfirmationRequired.
func confirmTargetObjectZoneOverlapTx(ctx context.Context, tx pgx.Tx, k targetObjectKind, id string, confirmed bool) error {
	if confirmed {
		return nil
	}
	var overlap bool
	if err := tx.QueryRow(ctx, `
		SELECT visibility <> 'private' AND lifecycle_owner_kind = 'user'
		   AND skadia_shape_touches(geom, NULL, skadia_privacy_zones_geom(owner_user_id))
		FROM `+k.table+`
		WHERE id = $1`, id).Scan(&overlap); err != nil {
		return fmt.Errorf("check target %s against privacy zones: %w", k.kind, err)
	}
	if overlap {
		return ErrPrivacyZoneConfirmationRequired
	}
	return nil
}
