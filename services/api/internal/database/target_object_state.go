package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// targetObjectKind names what differs between places and regions. Everything
// else about them has one implementation.
type targetObjectKind struct {
	kind     string // object_kind of the search projection
	table    string
	subkind  string // column and field with the kind the user chose
	subkinds map[string]struct{}
	shapes   map[string]struct{} // GeoJSON types
	stored   string              // turns the geometry of a request into the stored one
	bounds   string
	centroid string
}

var (
	targetPlaces = targetObjectKind{
		kind: accesssql.PlaceKind, table: accesssql.PlaceTable, subkind: "place_kind", subkinds: allowedTargetPlaceKinds,
		shapes: map[string]struct{}{"Point": {}}, stored: "%s",
		bounds: "geom", centroid: "geom",
	}
	targetRegions = targetObjectKind{
		kind: accesssql.RegionKind, table: accesssql.RegionTable, subkind: "region_kind", subkinds: allowedTargetRegionKinds,
		shapes: map[string]struct{}{"Polygon": {}, "MultiPolygon": {}}, stored: "ST_Multi(%s)",
		bounds: "ST_Envelope(geom)", centroid: "ST_PointOnSurface(geom)",
	}
)

// storedShape is the geometry stored for a GeoJSON parameter, without altitudes.
func (k targetObjectKind) storedShape(param string) string {
	return fmt.Sprintf(k.stored, "ST_SetSRID(ST_Force2D(ST_GeomFromGeoJSON("+param+")), 4326)")
}

// makeTargetObjectsPrivateTx makes the places and regions private that meet
// where, and returns them. It locks places before regions, each by ID, and
// checks where under the lock: what its owner has changed meanwhile so that it
// no longer applies stays as it is. where may use only columns both tables have.
func makeTargetObjectsPrivateTx(ctx context.Context, tx pgx.Tx, where string, args ...any) (places, regions []model.TargetObjectRef, err error) {
	if places, err = makeTargetKindPrivateTx(ctx, tx, targetPlaces, where, args...); err != nil {
		return nil, nil, err
	}
	if regions, err = makeTargetKindPrivateTx(ctx, tx, targetRegions, where, args...); err != nil {
		return nil, nil, err
	}
	return places, regions, nil
}

func makeTargetKindPrivateTx(ctx context.Context, tx pgx.Tx, k targetObjectKind, where string, args ...any) ([]model.TargetObjectRef, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, name FROM `+k.table+` WHERE `+where+` ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return nil, fmt.Errorf("lock %s to make private: %w", k.table, err)
	}
	refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.TargetObjectRef, error) {
		ref := model.TargetObjectRef{Kind: k.kind}
		err := row.Scan(&ref.ID, &ref.Name)
		return ref, err
	})
	if err != nil {
		return nil, fmt.Errorf("lock %s to make private: %w", k.table, err)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.ID
	}
	if _, err := tx.Exec(ctx, `
		UPDATE `+k.table+`
		SET visibility = 'private', access_scope_id = NULL, updated_at = NOW()
		WHERE id = ANY($1::uuid[])
	`, ids); err != nil {
		return nil, fmt.Errorf("make %s private: %w", k.table, err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE target_object_search_projection
		SET visibility = 'private', access_scope_id = NULL, updated_at = NOW()
		WHERE object_kind = $1 AND object_id = ANY($2::uuid[])
	`, k.kind, ids); err != nil {
		return nil, fmt.Errorf("make projection of %s private: %w", k.table, err)
	}
	return refs, nil
}

// rebuildTargetObjectProjectionTx writes the search row of one place or region.
// Archived objects have none.
func rebuildTargetObjectProjectionTx(ctx context.Context, tx pgx.Tx, k targetObjectKind, id string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM target_object_search_projection WHERE object_kind = $1 AND object_id = $2`, k.kind, id); err != nil {
		return fmt.Errorf("delete projection of %s: %w", k.table, err)
	}
	return insertTargetObjectProjectionsTx(ctx, tx, k, `id = $1`, id)
}

// lockOwnedTargetObjectsTx locks all places of the user and then all regions,
// also the private ones: one of them may be about to become public.
func lockOwnedTargetObjectsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	for _, k := range []targetObjectKind{targetPlaces, targetRegions} {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM `+k.table+` WHERE owner_user_id = $1 ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
			return fmt.Errorf("lock %s of their owner: %w", k.table, err)
		}
	}
	return nil
}

// RebuildOwnedTargetObjectProjectionsTx writes the search rows of all places
// and regions of an account. The locks keep new objects and steps that make some
// of them private away from the rows this replaces.
func RebuildOwnedTargetObjectProjectionsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if err := lockPrivacyZonesTx(ctx, tx, userID, true); err != nil {
		return err
	}
	if err := lockOwnedTargetObjectsTx(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM target_object_search_projection WHERE owner_user_id = $1`, userID); err != nil {
		return fmt.Errorf("delete target object projections: %w", err)
	}
	for _, k := range []targetObjectKind{targetPlaces, targetRegions} {
		if err := insertTargetObjectProjectionsTx(ctx, tx, k, `owner_user_id = $1`, userID); err != nil {
			return err
		}
	}
	return nil
}

func insertTargetObjectProjectionsTx(ctx context.Context, tx pgx.Tx, k targetObjectKind, where string, args ...any) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO target_object_search_projection (
			object_kind, object_id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
			name, object_subkind, visibility, access_scope_id, geom, bounds, centroid,
			external_ref_kind, updated_at, archived_at
		)
		SELECT
			'`+k.kind+`', id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
			name, `+k.subkind+`, visibility, access_scope_id, geom, `+k.bounds+`, `+k.centroid+`,
			CASE WHEN external_ref_visibility IN ('shared_safe', 'public_safe') THEN external_ref_kind ELSE NULL END,
			updated_at, archived_at
		FROM `+k.table+`
		WHERE archived_at IS NULL AND `+where, args...); err != nil {
		return fmt.Errorf("write projection of %s: %w", k.table, err)
	}
	return nil
}
