package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Privacy zones and places and regions follow the rules for segments
// (segment_zones.go): the same locks, and the same question to the owner.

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
