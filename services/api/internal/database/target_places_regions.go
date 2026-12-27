package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var ErrTargetNotFound = errors.New("target not found")

func (db *DB) CreateTargetPlace(ctx context.Context, userID string, input model.TargetPlaceCreate) (*model.TargetPlace, error) {
	var place model.TargetPlace
	if err := db.createTargetObject(ctx, targetPlaces, userID, input.TargetObjectCreate, input.PlaceKind, &place.TargetObject, &place.PlaceKind); err != nil {
		return nil, err
	}
	return &place, nil
}

func (db *DB) UpdateTargetPlace(ctx context.Context, userID, id string, input model.TargetPlaceUpdate) (*model.TargetPlace, error) {
	var place model.TargetPlace
	if err := db.updateTargetObject(ctx, targetPlaces, userID, id, input.TargetObjectUpdate, input.PlaceKind, &place.TargetObject, &place.PlaceKind); err != nil {
		return nil, err
	}
	return &place, nil
}

func (db *DB) ArchiveTargetPlace(ctx context.Context, userID, id string) error {
	return db.archiveTargetObject(ctx, targetPlaces, userID, id)
}

func (db *DB) GetTargetPlace(ctx context.Context, userID, id string, visibleScopes []string) (*model.TargetPlace, error) {
	return db.GetTargetPlaceWithAccess(ctx, userID, id, visibleScopes, false)
}

func (db *DB) GetTargetPlaceWithAccess(ctx context.Context, userID, id string, visibleScopes []string, isAdmin bool) (*model.TargetPlace, error) {
	var place model.TargetPlace
	if err := db.getTargetObject(ctx, targetPlaces, userID, id, visibleScopes, isAdmin, &place.TargetObject, &place.PlaceKind); err != nil {
		return nil, err
	}
	return &place, nil
}

func (db *DB) ListTargetPlaces(ctx context.Context, params model.ListTargetObjectsParams) ([]model.TargetPlace, error) {
	return listTargetObjects(ctx, db, targetPlaces, params, func(o model.TargetObject, kind string) model.TargetPlace {
		return model.TargetPlace{TargetObject: o, PlaceKind: kind}
	})
}

func (db *DB) CreateTargetRegion(ctx context.Context, userID string, input model.TargetRegionCreate) (*model.TargetRegion, error) {
	var region model.TargetRegion
	if err := db.createTargetObject(ctx, targetRegions, userID, input.TargetObjectCreate, input.RegionKind, &region.TargetObject, &region.RegionKind); err != nil {
		return nil, err
	}
	return &region, nil
}

func (db *DB) UpdateTargetRegion(ctx context.Context, userID, id string, input model.TargetRegionUpdate) (*model.TargetRegion, error) {
	var region model.TargetRegion
	if err := db.updateTargetObject(ctx, targetRegions, userID, id, input.TargetObjectUpdate, input.RegionKind, &region.TargetObject, &region.RegionKind); err != nil {
		return nil, err
	}
	return &region, nil
}

func (db *DB) ArchiveTargetRegion(ctx context.Context, userID, id string) error {
	return db.archiveTargetObject(ctx, targetRegions, userID, id)
}

func (db *DB) GetTargetRegion(ctx context.Context, userID, id string, visibleScopes []string) (*model.TargetRegion, error) {
	return db.GetTargetRegionWithAccess(ctx, userID, id, visibleScopes, false)
}

func (db *DB) GetTargetRegionWithAccess(ctx context.Context, userID, id string, visibleScopes []string, isAdmin bool) (*model.TargetRegion, error) {
	var region model.TargetRegion
	if err := db.getTargetObject(ctx, targetRegions, userID, id, visibleScopes, isAdmin, &region.TargetObject, &region.RegionKind); err != nil {
		return nil, err
	}
	return &region, nil
}

func (db *DB) ListTargetRegions(ctx context.Context, params model.ListTargetObjectsParams) ([]model.TargetRegion, error) {
	return listTargetObjects(ctx, db, targetRegions, params, func(o model.TargetObject, kind string) model.TargetRegion {
		return model.TargetRegion{TargetObject: o, RegionKind: kind}
	})
}

func (db *DB) createTargetObject(ctx context.Context, k targetObjectKind, userID string, input model.TargetObjectCreate, subkind string, out *model.TargetObject, outSubkind *string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("%w: owner user is required", ErrTargetValidation)
	}
	visibility := targetVisibilityOrDefault(input.Visibility)
	if err := db.validateTargetAccessForUserOwner(ctx, visibility, input.AccessScopeID, userID); err != nil {
		return err
	}
	if strings.TrimSpace(input.Name) == "" || strings.TrimSpace(subkind) == "" || strings.TrimSpace(input.GeometryGeoJSON) == "" {
		return fmt.Errorf("%w: name, %s, and geometry are required", ErrTargetValidation, k.subkind)
	}
	refVisibility := targetExternalRefVisibility(input.ExternalRefVisibility)
	if err := validateTargetObjectFields(k, &subkind, &input.GeometryGeoJSON, &refVisibility); err != nil {
		return err
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin create target %s: %w", k.kind, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := LockZonesForNewObjectsTx(ctx, tx, userID); err != nil {
		return err
	}
	if err := scanTargetObject(tx.QueryRow(ctx, `
		INSERT INTO `+k.table+` (
			owner_user_id, name, description, `+k.subkind+`, geom, visibility,
			access_scope_id, origin_key, external_ref_kind, external_ref_id,
			external_ref, external_ref_visibility, metadata, created_by
		)
		VALUES (
			$1, $2, $3, $4, `+k.storedShape("$5")+`,
			$6, $7, $8, $9, $10, $11, $12, $13, $1
		)
		RETURNING `+k.columnsSQL(""),
		userID, strings.TrimSpace(input.Name), input.Description, strings.TrimSpace(subkind),
		input.GeometryGeoJSON, visibility, input.AccessScopeID, targetOriginKey(input.OriginKey),
		input.ExternalRefKind, input.ExternalRefID, input.ExternalRef,
		refVisibility, targetMetadata(input.Metadata),
	), out, outSubkind); err != nil {
		return fmt.Errorf("insert target %s: %w", k.kind, err)
	}
	if visibility != "private" {
		if err := confirmTargetObjectZoneOverlapTx(ctx, tx, k, out.ID, input.PrivacyZoneConfirmed); err != nil {
			return err
		}
	}
	if err := rebuildTargetObjectProjectionTx(ctx, tx, k, out.ID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit create target %s: %w", k.kind, err)
	}
	return nil
}

func (db *DB) updateTargetObject(ctx context.Context, k targetObjectKind, userID, id string, input model.TargetObjectUpdate, subkind *string, out *model.TargetObject, outSubkind *string) error {
	userID = strings.TrimSpace(userID)
	id = strings.TrimSpace(id)
	if userID == "" || id == "" {
		return fmt.Errorf("%w: owner user and %s id are required", ErrTargetValidation, k.kind)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin update target %s: %w", k.kind, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var next model.TargetObject
	var nextSubkind string
	if err := scanTargetObject(tx.QueryRow(ctx, `SELECT `+k.columnsSQL("")+` FROM `+k.table+` WHERE id = $1 AND archived_at IS NULL FOR UPDATE`, id), &next, &nextSubkind); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTargetNotFound
		}
		return fmt.Errorf("load target %s for update: %w", k.kind, err)
	}
	rights, err := targetUpdateRightsTx(ctx, tx, k.kind, id, next.OwnerUserID, userID)
	if err != nil {
		return err
	}
	defer answerTargetObjectUpdate(out, rights, userID)
	if err := validateTargetObjectFields(k, subkind, input.GeometryGeoJSON, input.ExternalRefVisibility); err != nil {
		return err
	}
	if err := dropUnchangedTargetFieldsTx(ctx, tx, k, &next, nextSubkind, &input, &subkind); err != nil {
		return err
	}
	needed := targetObjectUpdatePermissions(input, subkind)
	if len(needed) == 0 {
		*out, *outSubkind = next, nextSubkind
		return nil
	}
	if err := requireTargetUpdateRights(rights, needed); err != nil {
		return err
	}
	before := next
	applyTargetObjectUpdate(&next, &nextSubkind, input, subkind)
	if err := db.validateTargetAccessForExistingOwner(ctx, next.Visibility, next.AccessScopeID, next.OwnerUserID); err != nil {
		return err
	}

	shape := "geom"
	args := []any{id, next.Name, next.Description, nextSubkind, next.Visibility, next.AccessScopeID,
		next.ExternalRefKind, next.ExternalRefID, next.ExternalRef, next.ExternalRefVisibility, next.Metadata}
	if input.GeometryGeoJSON != nil {
		args = append(args, *input.GeometryGeoJSON)
		shape = k.storedShape(fmt.Sprintf("$%d", len(args)))
	}
	if err := scanTargetObject(tx.QueryRow(ctx, `
		UPDATE `+k.table+`
		SET name = $2,
		    description = $3,
		    `+k.subkind+` = $4,
		    geom = `+shape+`,
		    visibility = $5,
		    access_scope_id = $6,
		    external_ref_kind = $7,
		    external_ref_id = $8,
		    external_ref = $9,
		    external_ref_visibility = $10,
		    metadata = $11,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING `+k.columnsSQL(""), args...), out, outSubkind); err != nil {
		return fmt.Errorf("update target %s: %w", k.kind, err)
	}
	if showsTargetObjectMore(&before, &next, input.GeometryGeoJSON != nil) {
		if err := confirmTargetObjectZoneOverlapTx(ctx, tx, k, id, input.PrivacyZoneConfirmed); err != nil {
			return err
		}
	}
	if err := rebuildTargetObjectProjectionTx(ctx, tx, k, id); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit update target %s: %w", k.kind, err)
	}
	return nil
}

// answerTargetObjectUpdate makes the answer what a following read would return.
func answerTargetObjectUpdate(out *model.TargetObject, rights []string, userID string) {
	if out.OwnerUserID == nil || *out.OwnerUserID != userID {
		out.EffectivePermissions = rights
	}
	redactTargetObjectForViewer(out, model.ListTargetObjectsParams{UserID: userID})
}

// applyTargetObjectUpdate puts the changed fields into next, except the shape:
// the database derives the stored one from the request.
func applyTargetObjectUpdate(next *model.TargetObject, nextSubkind *string, input model.TargetObjectUpdate, subkind *string) {
	if input.Name != nil {
		next.Name = strings.TrimSpace(*input.Name)
	}
	next.Description = cmp.Or(input.Description, next.Description)
	if subkind != nil {
		*nextSubkind = strings.TrimSpace(*subkind)
	}
	next.ExternalRefKind = cmp.Or(input.ExternalRefKind, next.ExternalRefKind)
	next.ExternalRefID = cmp.Or(input.ExternalRefID, next.ExternalRefID)
	next.ExternalRef = cmp.Or(input.ExternalRef, next.ExternalRef)
	if input.ExternalRefVisibility != nil {
		next.ExternalRefVisibility = targetExternalRefVisibility(*input.ExternalRefVisibility)
	}
	if input.Metadata != nil {
		next.Metadata = targetMetadata(*input.Metadata)
	}
	if input.Visibility != nil {
		next.Visibility = targetVisibilityOrDefault(*input.Visibility)
	}
	next.AccessScopeID = cmp.Or(input.AccessScopeID, next.AccessScopeID)
	if next.Visibility != "shared" {
		next.AccessScopeID = nil
	}
}

// dropUnchangedTargetFieldsTx leaves only the fields in the request that change
// the object: a client may send back what it was given, and that needs no
// permission. References always count as a change. Not everyone who may edit an
// object sees them, and the answer would tell whether a guess is right.
func dropUnchangedTargetFieldsTx(ctx context.Context, tx pgx.Tx, k targetObjectKind, current *model.TargetObject, currentSubkind string, input *model.TargetObjectUpdate, subkind **string) error {
	if input.Name != nil && strings.TrimSpace(*input.Name) == current.Name {
		input.Name = nil
	}
	if input.Description != nil && current.Description != nil && *input.Description == *current.Description {
		input.Description = nil
	}
	if *subkind != nil && strings.TrimSpace(**subkind) == currentSubkind {
		*subkind = nil
	}
	if input.Metadata != nil && sameJSON(targetMetadata(*input.Metadata), targetMetadata(current.Metadata)) {
		input.Metadata = nil
	}
	visibility := current.Visibility
	if input.Visibility != nil {
		visibility = targetVisibilityOrDefault(*input.Visibility)
		if visibility == current.Visibility {
			input.Visibility = nil
		}
	}
	if input.AccessScopeID != nil && (visibility != "shared" || current.AccessScopeID != nil && *input.AccessScopeID == *current.AccessScopeID) {
		input.AccessScopeID = nil
	}
	if input.GeometryGeoJSON != nil {
		var same bool
		if err := tx.QueryRow(ctx, `SELECT ST_AsGeoJSON(`+k.storedShape("$1")+`)::text = $2`, *input.GeometryGeoJSON, current.GeometryGeoJSON).Scan(&same); err != nil {
			return fmt.Errorf("compare the geometry of target %s: %w", k.kind, err)
		}
		if same {
			input.GeometryGeoJSON = nil
		}
	}
	return nil
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// jsonValuesEqual reports whether two values have the same JSON content.
func jsonValuesEqual(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && sameJSON(x, y)
}

func (db *DB) getTargetObject(ctx context.Context, k targetObjectKind, userID, id string, visibleScopes []string, isAdmin bool, out *model.TargetObject, outSubkind *string) error {
	params := model.ListTargetObjectsParams{UserID: userID, IsAdmin: isAdmin, VisibleAccessScopeIDs: visibleScopes}
	args, query := k.visibleSelectSQL(params)
	args = append(args, id)
	query += fmt.Sprintf(" AND t.id = $%d", len(args))
	if err := scanTargetObject(db.Pool.QueryRow(ctx, query, args...), out, outSubkind, &out.EffectivePermissions); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTargetNotFound
		}
		return err
	}
	redactTargetObjectForViewer(out, params)
	return nil
}

func listTargetObjects[T any](ctx context.Context, db *DB, k targetObjectKind, params model.ListTargetObjectsParams, build func(o model.TargetObject, subkind string) T) ([]T, error) {
	args, query := k.visibleSelectSQL(params)
	query = appendTargetObjectFilters(query, &args, params, "p")
	query += fmt.Sprintf(" ORDER BY p.updated_at DESC, p.object_id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, targetLimit(params.Limit), targetOffset(params.Offset))

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", k.table, err)
	}
	defer rows.Close()

	objects := []T{}
	for rows.Next() {
		var object model.TargetObject
		var subkind string
		if err := scanTargetObject(rows, &object, &subkind, &object.EffectivePermissions); err != nil {
			return nil, err
		}
		redactTargetObjectForViewer(&object, params)
		if !params.IncludeGeometry {
			object.GeometryGeoJSON = ""
		}
		objects = append(objects, build(object, subkind))
	}
	return objects, rows.Err()
}

func (db *DB) validateTargetAccessForUserOwner(ctx context.Context, visibility string, accessScopeID *string, userID string) error {
	if err := validateTargetVisibilityAccessPair(visibility, accessScopeID); err != nil {
		return err
	}
	if visibility == "shared" {
		if err := db.ValidateObjectAccessScopeForTargetOwner(ctx, *accessScopeID, "user", userID, ""); err != nil {
			return fmt.Errorf("%w: %v", ErrTargetValidation, err)
		}
	}
	return nil
}

func (db *DB) archiveTargetObject(ctx context.Context, k targetObjectKind, userID, id string) error {
	userID = strings.TrimSpace(userID)
	id = strings.TrimSpace(id)
	if userID == "" || id == "" {
		return fmt.Errorf("%w: owner user and object id are required", ErrTargetValidation)
	}
	canEdit, err := db.CanEditTarget(ctx, userID, k.kind, id, "hide_or_archive")
	if err != nil {
		return err
	}
	if !canEdit {
		return ErrTargetNotFound
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin archive target object: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE `+k.table+`
		SET archived_at = COALESCE(archived_at, NOW()),
		    updated_at = NOW()
		WHERE id = $1 AND archived_at IS NULL
	`, id)
	if err != nil {
		return fmt.Errorf("archive %s: %w", k.kind, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTargetNotFound
	}
	if err := rebuildTargetObjectProjectionTx(ctx, tx, k, id); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit archive target object: %w", err)
	}
	return nil
}

func targetObjectVisibilityWhere(alias string, params model.ListTargetObjectsParams) ([]any, string) {
	var userArg any
	if strings.TrimSpace(params.UserID) != "" {
		userArg = strings.TrimSpace(params.UserID)
	}
	args := []any{userArg, params.IsAdmin, params.VisibleAccessScopeIDs}
	visible := visibleTargetObjectSQL(alias, "$1::uuid", "$2::boolean", "$2::boolean", "$3::uuid[]")
	return args, targetVisibilityModeSQL(alias, params.VisibilityMode, visible)
}

// visibleTargetObjectSQL decides who sees a place or region. alias names a row
// of target_object_search_projection.
func visibleTargetObjectSQL(alias, userExpr, adminExpr, seesDeletedExpr, scopesExpr string) string {
	return targetAccessSQL(alias, alias+".object_kind", alias+".object_id", userExpr, adminExpr, seesDeletedExpr, scopesExpr)
}

// visibleTargetCollectionSQL decides who sees a collection. alias names a row
// of target_collection_summary_projection.
func visibleTargetCollectionSQL(alias, userExpr, adminExpr, seesDeletedExpr, scopesExpr string) string {
	return targetAccessSQL(alias, "'collection'", alias+".collection_id", userExpr, adminExpr, seesDeletedExpr, scopesExpr)
}

// targetAccessSQL is the one rule for who sees a place, region or collection:
// its owner, an administrator, everyone if it is public, and those with a
// share or a governance permission. What belongs to a deleted account is left
// to the first two and to those for whom seesDeletedExpr holds.
func targetAccessSQL(alias, kindExpr, idExpr, userExpr, adminExpr, seesDeletedExpr, scopesExpr string) string {
	return fmt.Sprintf(`(
		%[1]s.owner_user_id = %[2]s
		OR %[3]s = true
		OR ((
			%[1]s.visibility = 'public'
			OR (%[1]s.visibility = 'shared' AND %[1]s.access_scope_id = ANY(%[4]s))
			OR %[5]s
		) AND %[6]s)
	)`, alias, userExpr, adminExpr, scopesExpr, governanceTargetVisibleSQL(kindExpr, idExpr, userExpr),
		keptForViewerSQL(seesDeletedExpr, noDeletedAccountSQL(alias+".owner_user_id")))
}

// targetVisibilityModeSQL narrows what the viewer sees to one visibility.
func targetVisibilityModeSQL(alias, mode, visible string) string {
	switch mode = strings.TrimSpace(mode); mode {
	case "", "visible", "all":
		return visible
	case "public", "shared", "private":
		return fmt.Sprintf("(%s.visibility = '%s' AND %s)", alias, mode, visible)
	default:
		return "FALSE"
	}
}

func appendTargetObjectFilters(query string, args *[]any, params model.ListTargetObjectsParams, alias string) string {
	if params.OnlyOwn {
		query += " AND " + alias + ".owner_user_id = $1::uuid" // the user of targetObjectVisibilityWhere
	}
	if len(params.Kinds) > 0 {
		*args = append(*args, params.Kinds)
		query += fmt.Sprintf(" AND %s.object_subkind = ANY($%d::text[])", alias, len(*args))
	}
	if params.Search != "" {
		*args = append(*args, "%"+strings.TrimSpace(params.Search)+"%")
		query += fmt.Sprintf(" AND %s.name ILIKE $%d", alias, len(*args))
	}
	if params.BBox != nil {
		*args = append(*args, params.BBox.MinLon, params.BBox.MinLat, params.BBox.MaxLon, params.BBox.MaxLat)
		query += fmt.Sprintf(" AND %s.bounds && ST_MakeEnvelope($%d, $%d, $%d, $%d, 4326)", alias, len(*args)-3, len(*args)-2, len(*args)-1, len(*args))
	}
	return query
}

// visibleSelectSQL reads the objects t the user may see, with the permissions of
// the user and their search rows p.
func (k targetObjectKind) visibleSelectSQL(params model.ListTargetObjectsParams) ([]any, string) {
	args, where := targetObjectVisibilityWhere("p", params)
	return args, `SELECT ` + k.columnsSQL("t.") + `, ` + governanceEffectivePermissionsSQL(k.kind, "t.id", "$1::uuid") + `
		FROM ` + k.table + ` t
		JOIN target_object_search_projection p ON p.object_kind = '` + k.kind + `' AND p.object_id = t.id
		WHERE p.archived_at IS NULL
		  AND ` + where
}

// columnsSQL lists the columns scanTargetObject reads. alias is empty or ends
// with a dot.
func (k targetObjectKind) columnsSQL(alias string) string {
	return strings.ReplaceAll(`@id, @owner_user_id, @lifecycle_owner_kind, @lifecycle_owner_ref,
		@name, @description, @`+k.subkind+`, ST_AsGeoJSON(@geom)::text,
		@visibility, @access_scope_id, @origin_key, @external_ref_kind,
		@external_ref_id, @external_ref, @external_ref_visibility, @metadata,
		@created_by, @created_at, @updated_at, @archived_at`, "@", alias)
}

func scanTargetObject(row pgx.Row, o *model.TargetObject, subkind *string, more ...any) error {
	return row.Scan(append([]any{
		&o.ID, &o.OwnerUserID, &o.LifecycleOwnerKind, &o.LifecycleOwnerRef,
		&o.Name, &o.Description, subkind, &o.GeometryGeoJSON,
		&o.Visibility, &o.AccessScopeID, &o.OriginKey, &o.ExternalRefKind,
		&o.ExternalRefID, &o.ExternalRef, &o.ExternalRefVisibility, &o.Metadata,
		&o.CreatedBy, &o.CreatedAt, &o.UpdatedAt, &o.ArchivedAt,
	}, more...)...)
}

func redactTargetObjectForViewer(o *model.TargetObject, params model.ListTargetObjectsParams) {
	if targetObjectCanSeeExternalRef(o.OwnerUserID, o.Visibility, o.ExternalRefVisibility, params.UserID, params.IsAdmin, o.EffectivePermissions) {
		return
	}
	o.ExternalRefKind = nil
	o.ExternalRefID = nil
	o.ExternalRef = nil
}

func targetObjectCanSeeExternalRef(ownerUserID *string, visibility, refVisibility, userID string, isAdmin bool, effectivePermissions []string) bool {
	if isAdmin {
		return true
	}
	if ownerUserID != nil && strings.TrimSpace(userID) != "" && *ownerUserID == strings.TrimSpace(userID) {
		return true
	}
	if slices.Contains(effectivePermissions, "link_external_refs") {
		return true
	}
	switch strings.TrimSpace(refVisibility) {
	case "public_safe":
		return true
	case "shared_safe":
		return strings.TrimSpace(visibility) == "shared" && strings.TrimSpace(userID) != ""
	default:
		return false
	}
}

func targetColumnPrefix(alias string) string {
	if strings.TrimSpace(alias) == "" {
		return ""
	}
	return strings.TrimSpace(alias) + "."
}

func (db *DB) validateTargetAccessForExistingOwner(ctx context.Context, visibility string, accessScopeID *string, ownerUserID *string) error {
	if ownerUserID == nil || strings.TrimSpace(*ownerUserID) == "" {
		if err := validateTargetVisibilityAccessPair(visibility, accessScopeID); err != nil {
			return err
		}
		if strings.TrimSpace(visibility) == "shared" {
			return fmt.Errorf("%w: shared targets require a user owner", ErrTargetValidation)
		}
		return nil
	}
	return db.validateTargetAccessForUserOwner(ctx, visibility, accessScopeID, *ownerUserID)
}

// targetUpdatePermissions are those that allow some change of an object.
var targetUpdatePermissions = []string{"edit_metadata", "edit_geometry", "link_external_refs", "publish"}

// targetUpdateRightsTx returns what the user may change about the object: the
// owner everything, others what their roles allow. Those who may change nothing
// get ErrTargetNotFound.
func targetUpdateRightsTx(ctx context.Context, tx pgx.Tx, targetKind, targetID string, ownerUserID *string, userID string) ([]string, error) {
	if ownerUserID != nil && *ownerUserID == userID {
		return targetUpdatePermissions, nil
	}
	var rights []string
	if err := tx.QueryRow(ctx, `
		SELECT CASE WHEN `+targetKeptSQL(targetKindLiteral(targetKind), "$1::uuid")+`
			THEN `+governanceEffectivePermissionsSQL(targetKind, "$1::uuid", "$2::uuid")+` ELSE '{}' END`,
		targetID, userID).Scan(&rights); err != nil {
		return nil, fmt.Errorf("load permissions for target %s: %w", targetKind, err)
	}
	if !slices.ContainsFunc(rights, func(right string) bool { return slices.Contains(targetUpdatePermissions, right) }) {
		return nil, ErrTargetNotFound
	}
	return rights, nil
}

// requireTargetUpdateRights compares the rights with the permissions that the
// changed fields need.
func requireTargetUpdateRights(rights, needed []string) error {
	if len(needed) == 0 {
		needed = []string{"edit_metadata"}
	}
	for _, permission := range needed {
		if !slices.Contains(rights, permission) {
			return ErrTargetNotFound
		}
	}
	return nil
}

func targetObjectUpdatePermissions(input model.TargetObjectUpdate, subkind *string) []string {
	var permissions []string
	if input.Name != nil || input.Description != nil || subkind != nil || input.Metadata != nil {
		permissions = append(permissions, "edit_metadata")
	}
	if input.GeometryGeoJSON != nil {
		permissions = append(permissions, "edit_geometry")
	}
	if input.ExternalRefKind != nil || input.ExternalRefID != nil || input.ExternalRef != nil || input.ExternalRefVisibility != nil {
		permissions = append(permissions, "link_external_refs")
	}
	if input.Visibility != nil || input.AccessScopeID != nil {
		permissions = append(permissions, "publish")
	}
	return permissions
}

func uniqueTargetPermissions(permissions []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(permissions))
	for _, permission := range permissions {
		if _, ok := seen[permission]; ok {
			continue
		}
		seen[permission] = struct{}{}
		out = append(out, permission)
	}
	return out
}

// validateTargetObjectFields checks the fields of a place or region that a
// request sets.
func validateTargetObjectFields(k targetObjectKind, subkind, geometryGeoJSON, externalRefVisibility *string) error {
	if subkind != nil {
		if err := validateTargetEnum(*subkind, k.subkind, k.subkinds); err != nil {
			return err
		}
	}
	if geometryGeoJSON != nil {
		if err := validateTargetGeoJSONKind(*geometryGeoJSON, k.shapes); err != nil {
			return err
		}
	}
	if externalRefVisibility != nil {
		return validateTargetEnum(*externalRefVisibility, "external_ref_visibility", allowedTargetExternalRefVisibility)
	}
	return nil
}

func validateTargetGeoJSONKind(raw string, allowed map[string]struct{}) error {
	var body struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return fmt.Errorf("%w: invalid GeoJSON geometry", ErrTargetValidation)
	}
	if _, ok := allowed[body.Type]; !ok {
		return fmt.Errorf("%w: unsupported GeoJSON geometry type %q", ErrTargetValidation, body.Type)
	}
	if len(body.Coordinates) == 0 {
		return fmt.Errorf("%w: GeoJSON geometry requires coordinates", ErrTargetValidation)
	}
	switch body.Type {
	case "Point":
		var point []float64
		if err := json.Unmarshal(body.Coordinates, &point); err != nil || !validTargetPointCoordinates(point) {
			return fmt.Errorf("%w: invalid point coordinates", ErrTargetValidation)
		}
	case "Polygon":
		var polygon [][][]float64
		if err := json.Unmarshal(body.Coordinates, &polygon); err != nil || !validTargetPolygonCoordinates(polygon) {
			return fmt.Errorf("%w: invalid polygon coordinates", ErrTargetValidation)
		}
	case "MultiPolygon":
		var multipolygon [][][][]float64
		if err := json.Unmarshal(body.Coordinates, &multipolygon); err != nil || len(multipolygon) == 0 {
			return fmt.Errorf("%w: invalid multipolygon coordinates", ErrTargetValidation)
		}
		for _, polygon := range multipolygon {
			if !validTargetPolygonCoordinates(polygon) {
				return fmt.Errorf("%w: invalid multipolygon coordinates", ErrTargetValidation)
			}
		}
	}
	return nil
}

func validTargetPolygonCoordinates(polygon [][][]float64) bool {
	if len(polygon) == 0 {
		return false
	}
	for _, ring := range polygon {
		if len(ring) < 4 {
			return false
		}
		for _, point := range ring {
			if !validTargetPointCoordinates(point) {
				return false
			}
		}
		if first, last := ring[0], ring[len(ring)-1]; first[0] != last[0] || first[1] != last[1] {
			return false
		}
	}
	return true
}

func validTargetPointCoordinates(point []float64) bool {
	if len(point) < 2 {
		return false
	}
	for i := range 2 {
		if math.IsNaN(point[i]) || math.IsInf(point[i], 0) {
			return false
		}
	}
	return true
}

func targetLimit(limit int) int {
	if limit <= 0 || limit > 500 {
		return 100
	}
	return limit
}

func targetOffset(offset int) int {
	if offset < 0 {
		return 0
	}
	return offset
}

func targetVisibilityOrDefault(visibility string) string {
	if strings.TrimSpace(visibility) == "" {
		return "private"
	}
	return strings.TrimSpace(visibility)
}

func targetOriginKey(originKey string) string {
	if strings.TrimSpace(originKey) == "" {
		return "manual"
	}
	return strings.TrimSpace(originKey)
}

func targetExternalRefVisibility(value string) string {
	if strings.TrimSpace(value) == "" {
		return "owner_only"
	}
	return strings.TrimSpace(value)
}

func targetMetadata(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}
