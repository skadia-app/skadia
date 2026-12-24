package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) CreateTargetCollection(ctx context.Context, userID string, input model.TargetCollectionCreate) (*model.TargetCollection, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("%w: owner user is required", ErrTargetValidation)
	}
	visibility := targetVisibilityOrDefault(input.Visibility)
	if err := db.validateTargetAccessForUserOwner(ctx, visibility, input.AccessScopeID, userID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Name) == "" || strings.TrimSpace(input.CollectionKind) == "" {
		return nil, fmt.Errorf("%w: name and collection kind are required", ErrTargetValidation)
	}
	if err := validateTargetEnum(input.CollectionKind, "collection_kind", allowedTargetCollectionKinds); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.DisplayStyle) != "" {
		if err := validateTargetEnum(input.DisplayStyle, "display_style", allowedTargetDisplayStyles); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(input.DefaultSort) != "" {
		if err := validateTargetEnum(input.DefaultSort, "default_sort", allowedTargetDefaultSorts); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(input.ExternalRefVisibility) != "" {
		if err := validateTargetEnum(input.ExternalRefVisibility, "external_ref_visibility", allowedTargetExternalRefVisibility); err != nil {
			return nil, err
		}
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create target collection: %w", err)
	}
	defer tx.Rollback(ctx)

	collection, err := scanTargetCollection(tx.QueryRow(ctx, `
		INSERT INTO target_collections (
			owner_user_id, name, description, collection_kind, visibility,
			access_scope_id, display_style, default_sort, origin_key,
			external_ref_kind, external_ref_id, external_ref,
			external_ref_visibility, metadata, created_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $1)
		RETURNING `+targetCollectionColumnsSQL(""),
		userID, strings.TrimSpace(input.Name), input.Description, strings.TrimSpace(input.CollectionKind),
		visibility, input.AccessScopeID, targetDisplayStyle(input.DisplayStyle),
		targetDefaultSort(input.DefaultSort), targetOriginKey(input.OriginKey),
		input.ExternalRefKind, input.ExternalRefID, input.ExternalRef,
		targetExternalRefVisibility(input.ExternalRefVisibility), targetMetadata(input.Metadata),
	))
	if err != nil {
		return nil, fmt.Errorf("insert target collection: %w", err)
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, collection.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create target collection: %w", err)
	}
	return collection, nil
}

func (db *DB) UpdateTargetCollection(ctx context.Context, userID, id string, input model.TargetCollectionUpdate) (*model.TargetCollection, error) {
	userID = strings.TrimSpace(userID)
	id = strings.TrimSpace(id)
	if userID == "" || id == "" {
		return nil, fmt.Errorf("%w: owner user and collection id are required", ErrTargetValidation)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update target collection: %w", err)
	}
	defer tx.Rollback(ctx)

	current, err := scanTargetCollection(tx.QueryRow(ctx, `
		SELECT `+targetCollectionColumnsSQL("t")+`
		FROM target_collections t
		WHERE id = $1 AND archived_at IS NULL
		FOR UPDATE
	`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTargetNotFound
		}
		return nil, fmt.Errorf("load target collection: %w", err)
	}
	if err := db.requireTargetObjectUpdatePermissions(ctx, userID, "collection", id, current.OwnerUserID, targetCollectionUpdatePermissions(input)); err != nil {
		return nil, err
	}
	if input.CollectionKind != nil {
		if err := validateTargetEnum(*input.CollectionKind, "collection_kind", allowedTargetCollectionKinds); err != nil {
			return nil, err
		}
	}
	if input.DisplayStyle != nil {
		if err := validateTargetEnum(*input.DisplayStyle, "display_style", allowedTargetDisplayStyles); err != nil {
			return nil, err
		}
	}
	if input.DefaultSort != nil {
		if err := validateTargetEnum(*input.DefaultSort, "default_sort", allowedTargetDefaultSorts); err != nil {
			return nil, err
		}
	}
	if input.ExternalRefVisibility != nil {
		if err := validateTargetEnum(*input.ExternalRefVisibility, "external_ref_visibility", allowedTargetExternalRefVisibility); err != nil {
			return nil, err
		}
	}
	visibility := current.Visibility
	if input.Visibility != nil {
		visibility = targetVisibilityOrDefault(*input.Visibility)
	}
	accessScopeID := current.AccessScopeID
	if input.AccessScopeID != nil {
		accessScopeID = input.AccessScopeID
	}
	if visibility != "shared" {
		accessScopeID = nil
	}
	if err := db.validateTargetAccessForExistingOwner(ctx, visibility, accessScopeID, current.OwnerUserID); err != nil {
		return nil, err
	}
	name := current.Name
	if input.Name != nil {
		name = strings.TrimSpace(*input.Name)
	}
	kind := current.CollectionKind
	if input.CollectionKind != nil {
		kind = strings.TrimSpace(*input.CollectionKind)
	}
	displayStyle := current.DisplayStyle
	if input.DisplayStyle != nil {
		displayStyle = targetDisplayStyle(*input.DisplayStyle)
	}
	defaultSort := current.DefaultSort
	if input.DefaultSort != nil {
		defaultSort = targetDefaultSort(*input.DefaultSort)
	}
	externalRefVisibility := current.ExternalRefVisibility
	if input.ExternalRefVisibility != nil {
		externalRefVisibility = targetExternalRefVisibility(*input.ExternalRefVisibility)
	}
	metadata := current.Metadata
	if input.Metadata != nil {
		metadata = targetMetadata(*input.Metadata)
	}

	collection, err := scanTargetCollection(tx.QueryRow(ctx, `
		UPDATE target_collections
		SET name = $1,
		    description = COALESCE($2, description),
		    collection_kind = $3,
		    visibility = $4,
		    access_scope_id = $5,
		    display_style = $6,
		    default_sort = $7,
		    external_ref_kind = COALESCE($8, external_ref_kind),
		    external_ref_id = COALESCE($9, external_ref_id),
		    external_ref = COALESCE($10, external_ref),
		    external_ref_visibility = $11,
		    metadata = $12,
		    updated_at = NOW()
		WHERE id = $13 AND archived_at IS NULL
		RETURNING `+targetCollectionColumnsSQL(""),
		name, input.Description, kind, visibility, accessScopeID, displayStyle,
		defaultSort, input.ExternalRefKind, input.ExternalRefID, input.ExternalRef,
		externalRefVisibility, metadata, id,
	))
	if err != nil {
		return nil, fmt.Errorf("update target collection: %w", err)
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update target collection: %w", err)
	}
	return collection, nil
}

func (db *DB) ArchiveTargetCollection(ctx context.Context, userID, id string) error {
	userID = strings.TrimSpace(userID)
	id = strings.TrimSpace(id)
	if userID == "" || id == "" {
		return fmt.Errorf("%w: owner user and collection id are required", ErrTargetValidation)
	}
	canEdit, err := db.CanEditTarget(ctx, userID, "collection", id, "hide_or_archive")
	if err != nil {
		return err
	}
	if !canEdit {
		return ErrTargetNotFound
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin archive target collection: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE target_collections
		SET archived_at = COALESCE(archived_at, NOW()),
		    updated_at = NOW()
		WHERE id = $1 AND archived_at IS NULL
	`, id)
	if err != nil {
		return fmt.Errorf("archive target collection: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTargetNotFound
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *DB) GetTargetCollection(ctx context.Context, userID, id string, visibleScopes []string, includeMembers bool) (*model.TargetCollectionDetail, error) {
	return db.GetTargetCollectionWithAccess(ctx, userID, id, visibleScopes, false, includeMembers)
}

func (db *DB) GetTargetCollectionWithAccess(ctx context.Context, userID, id string, visibleScopes []string, isAdmin bool, includeMembers bool) (*model.TargetCollectionDetail, error) {
	params := model.ListTargetCollectionsParams{UserID: userID, IsAdmin: isAdmin, VisibleAccessScopeIDs: visibleScopes, Limit: 1}
	args, where := targetCollectionVisibilityWhere("s", params)
	args = append(args, id)
	collection, err := scanTargetCollectionWithEffectivePermissions(db.Pool.QueryRow(ctx, `
		SELECT `+targetCollectionColumnsSQL("c")+`,
		       `+governanceEffectivePermissionsSQL("collection", "c.id", "$1::uuid")+`
		FROM target_collections c
		JOIN target_collection_summary_projection s ON s.collection_id = c.id
		WHERE c.id = $`+fmt.Sprint(len(args))+`
		  AND s.archived_at IS NULL
		  AND `+where+`
		LIMIT 1
	`, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTargetNotFound
		}
		return nil, fmt.Errorf("get target collection: %w", err)
	}
	redactTargetCollectionForViewer(collection, params)
	detail := &model.TargetCollectionDetail{TargetCollection: *collection}
	if !includeMembers {
		return detail, nil
	}
	managementView := targetCollectionManagementView(collection, userID, params.IsAdmin)
	members, hidden, err := db.listTargetCollectionMembers(ctx, collection.ID, userID, visibleScopes, managementView, params.IsAdmin)
	if err != nil {
		return nil, err
	}
	detail.Members = members
	if managementView {
		detail.HiddenMemberCount = hidden
	}
	return detail, nil
}

func (db *DB) ListTargetCollections(ctx context.Context, params model.ListTargetCollectionsParams) ([]model.TargetCollectionSummary, error) {
	args, where := targetCollectionVisibilityWhere("s", params)
	page := `
		SELECT s.*
		FROM target_collection_summary_projection s
		WHERE s.archived_at IS NULL
		  AND ` + where
	if len(params.CollectionKinds) > 0 {
		args = append(args, params.CollectionKinds)
		page += fmt.Sprintf(" AND s.collection_kind = ANY($%d::text[])", len(args))
	}
	if strings.TrimSpace(params.Search) != "" {
		args = append(args, "%"+strings.TrimSpace(params.Search)+"%")
		page += fmt.Sprintf(" AND s.name ILIKE $%d", len(args))
	}
	if params.BBox != nil {
		args = append(args, params.BBox.MinLon, params.BBox.MinLat, params.BBox.MaxLon, params.BBox.MaxLat)
		page += fmt.Sprintf(" AND s.bounds && ST_MakeEnvelope($%d, $%d, $%d, $%d, 4326)", len(args)-3, len(args)-2, len(args)-1, len(args))
	}
	page += fmt.Sprintf(" ORDER BY s.updated_at DESC, s.collection_id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, targetLimit(params.Limit), targetOffset(params.Offset))

	// The stored counts leave out members of deleted accounts, which
	// administrators see.
	ownerCounts, allMembers := "s.owner_member_count, pub.member_count, s.owner_counts_by_kind, s.owner_counts_by_role", ""
	if params.IsAdmin {
		ownerCounts = "every.member_count, pub.member_count, every.counts_by_kind, every.counts_by_role"
		allMembers = `
		CROSS JOIN LATERAL ` + collectionMemberCountsSQL("s.collection_id", "true") + ` every`
	}
	// Members change their visibility on their own, so public counts are not
	// stored but counted for the collections of this page.
	query := `
		SELECT s.collection_id, s.owner_user_id, s.lifecycle_owner_kind, s.lifecycle_owner_ref,
		       s.name, s.collection_kind, s.visibility, s.access_scope_id,
		       CASE WHEN s.bounds IS NULL THEN NULL ELSE ST_AsGeoJSON(s.bounds)::text END,
		       ` + ownerCounts + `,
		       pub.counts_by_kind, pub.counts_by_role,
		       ` + governanceEffectivePermissionsSQL("collection", "s.collection_id", "$1::uuid") + `,
		       s.updated_at, s.archived_at
		FROM (` + page + `) s
		CROSS JOIN LATERAL ` + collectionMemberCountsSQL("s.collection_id", publicCollectionMemberSQL("m")) + ` pub` + allMembers + `
		ORDER BY s.updated_at DESC, s.collection_id DESC`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list target collections: %w", err)
	}
	defer rows.Close()
	var out []model.TargetCollectionSummary
	for rows.Next() {
		var summary model.TargetCollectionSummary
		if err := rows.Scan(
			&summary.ID, &summary.OwnerUserID, &summary.LifecycleOwnerKind, &summary.LifecycleOwnerRef,
			&summary.Name, &summary.CollectionKind, &summary.Visibility, &summary.AccessScopeID,
			&summary.BoundsGeoJSON, &summary.OwnerMemberCount, &summary.PublicMemberCount,
			&summary.OwnerCountsByKind, &summary.OwnerCountsByRole,
			&summary.PublicCountsByKind, &summary.PublicCountsByRole,
			&summary.EffectivePermissions,
			&summary.UpdatedAt, &summary.ArchivedAt,
		); err != nil {
			return nil, err
		}
		redactTargetCollectionSummaryForViewer(&summary, params)
		out = append(out, summary)
	}
	return out, rows.Err()
}

// collectionMemberCountsSQL counts the members m of a collection that fulfil the
// condition, in total, by kind and by role.
func collectionMemberCountsSQL(collectionID, condition string) string {
	return `(
			WITH members AS MATERIALIZED (
				SELECT m.member_kind, COALESCE(NULLIF(m.role, ''), 'member') AS role_key
				FROM target_collection_members m
				WHERE m.collection_id = ` + collectionID + `
				  AND m.removed_at IS NULL
				  AND ` + condition + `
			)
			SELECT
				(SELECT COUNT(*)::int FROM members) AS member_count,
				(
					SELECT COALESCE(jsonb_object_agg(member_kind, n ORDER BY member_kind), '{}'::jsonb)
					FROM (SELECT member_kind, COUNT(*)::int AS n FROM members GROUP BY member_kind) kinds
				) AS counts_by_kind,
				(
					SELECT COALESCE(jsonb_object_agg(role_key, n ORDER BY role_key), '{}'::jsonb)
					FROM (SELECT role_key, COUNT(*)::int AS n FROM members GROUP BY role_key) roles
				) AS counts_by_role
		)`
}

// publicCollectionMemberSQL reports whether everyone who may see the collection
// may also see this member. alias names a target_collection_members row.
func publicCollectionMemberSQL(alias string) string {
	return "(" + targetKeptSQL(alias+".member_kind", alias+".member_id") + " AND " + publishedCollectionMemberSQL(alias) + ")"
}

// publishedCollectionMemberSQL is publicCollectionMemberSQL without regard to
// deleted accounts.
func publishedCollectionMemberSQL(alias string) string {
	return strings.ReplaceAll(`(m.membership_visibility <> 'owner_only' AND CASE m.member_kind
		WHEN 'place' THEN EXISTS (SELECT 1 FROM target_places p WHERE p.id = m.member_id AND p.visibility = 'public' AND p.archived_at IS NULL)
		WHEN 'region' THEN EXISTS (SELECT 1 FROM target_regions r WHERE r.id = m.member_id AND r.visibility = 'public' AND r.archived_at IS NULL)
		WHEN 'collection' THEN EXISTS (SELECT 1 FROM target_collections c WHERE c.id = m.member_id AND c.visibility = 'public' AND c.archived_at IS NULL)
		WHEN 'course' THEN EXISTS (SELECT 1 FROM segments s WHERE s.id = m.member_id AND s.visibility = 'public')
		WHEN 'route_publication' THEN EXISTS (
			SELECT 1
			FROM route_course_publications rcp
			JOIN segments s ON s.id = rcp.course_segment_id
			WHERE rcp.id = m.member_id
			  AND rcp.retired_at IS NULL
			  AND s.visibility = 'public'
		)
		WHEN 'external_ref' THEN m.membership_visibility = 'public_safe'
		ELSE false
	END)`, "m.", alias+".")
}

func (db *DB) AddTargetCollectionMember(ctx context.Context, userID, collectionID string, input model.TargetCollectionMemberCreate) (*model.TargetCollectionMember, error) {
	userID = strings.TrimSpace(userID)
	collectionID = strings.TrimSpace(collectionID)
	if userID == "" || collectionID == "" {
		return nil, fmt.Errorf("%w: owner user and collection id are required", ErrTargetValidation)
	}
	memberKind := strings.TrimSpace(input.MemberKind)
	if err := validateTargetMemberInput(memberKind, input.MemberID, input.MemberRef); err != nil {
		return nil, err
	}
	bindingMode := "live_current"
	if input.BindingMode != nil && strings.TrimSpace(*input.BindingMode) != "" {
		bindingMode = strings.TrimSpace(*input.BindingMode)
	}
	if memberKind == "external_ref" && bindingMode != "external_ref" {
		return nil, fmt.Errorf("%w: external_ref members require external_ref binding", ErrTargetValidation)
	}
	if bindingMode == "external_ref" && (input.MemberRef == nil || !strings.HasPrefix(strings.TrimSpace(*input.MemberRef), "external:")) {
		return nil, fmt.Errorf("%w: external members require an external: ref", ErrTargetValidation)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin add target collection member: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := db.requireTargetCollectionMemberManagerTx(ctx, tx, collectionID, userID); err != nil {
		return nil, err
	}
	if err := db.validateTargetCollectionMemberVisibleTx(ctx, tx, userID, memberKind, input.MemberID); err != nil {
		return nil, err
	}
	if err := rejectRecursiveCollectionMemberTx(ctx, tx, collectionID, memberKind, input.MemberID); err != nil {
		return nil, err
	}
	member, err := scanTargetCollectionMember(tx.QueryRow(ctx, `
		INSERT INTO target_collection_members (
			collection_id, member_kind, member_id, member_ref, binding_mode,
			pinned_target_version_id, pinned_snapshot_id, member_owner_scope,
			member_visibility_snapshot, membership_visibility, origin_key,
			role, sort_order, display_name_override, metadata,
			valid_from, valid_until, added_by
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8,
			$9, $10, $11, $12, $13, $14, $15, $16, $17, $18
		)
		RETURNING `+targetCollectionMemberColumnsSQL(""),
		collectionID, memberKind, input.MemberID, input.MemberRef, bindingMode,
		input.PinnedTargetVersionID, input.PinnedSnapshotID, targetDefault(input.MemberOwnerScope, "unknown"),
		targetDefault(input.MemberVisibilitySnapshot, "unknown"), targetDefault(input.MembershipVisibility, "inherit_collection"),
		targetOriginKey(input.OriginKey), targetDefault(input.Role, "member"), input.SortOrder,
		input.DisplayNameOverride, targetMetadata(input.Metadata), input.ValidFrom, input.ValidUntil, userID,
	))
	if err != nil {
		return nil, fmt.Errorf("insert target collection member: %w", err)
	}
	if err := rebuildTargetCollectionMemberReverseIndexTx(ctx, tx, member.ID); err != nil {
		return nil, err
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, collectionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit add target collection member: %w", err)
	}
	return member, nil
}

// UpdateTargetCollectionMember changes an entry of a collection. To others than
// administrators, one that belongs to a deleted account does not exist.
func (db *DB) UpdateTargetCollectionMember(ctx context.Context, userID string, isAdmin bool, collectionID, memberID string, input model.TargetCollectionMemberUpdate) (*model.TargetCollectionMember, error) {
	userID = strings.TrimSpace(userID)
	collectionID = strings.TrimSpace(collectionID)
	memberID = strings.TrimSpace(memberID)
	if userID == "" || collectionID == "" || memberID == "" {
		return nil, fmt.Errorf("%w: owner user, collection id, and member id are required", ErrTargetValidation)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update target collection member: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := db.requireTargetCollectionMemberManagerTx(ctx, tx, collectionID, userID); err != nil {
		return nil, err
	}
	current, err := scanTargetCollectionMember(tx.QueryRow(ctx, `
		SELECT `+targetCollectionMemberColumnsSQL("m")+`
		FROM target_collection_members m
		WHERE m.id = $1 AND m.collection_id = $2 AND m.removed_at IS NULL
		  AND `+keptForViewerSQL("$3::boolean", targetKeptSQL("m.member_kind", "m.member_id"))+`
		FOR UPDATE
	`, memberID, collectionID, isAdmin))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTargetNotFound
		}
		return nil, err
	}
	bindingMode := current.BindingMode
	if input.BindingMode != nil {
		bindingMode = strings.TrimSpace(*input.BindingMode)
	}
	role := current.Role
	if input.Role != nil {
		role = strings.TrimSpace(*input.Role)
	}
	sortOrder := current.SortOrder
	if input.SortOrder != nil {
		sortOrder = *input.SortOrder
	}
	membershipVisibility := current.MembershipVisibility
	if input.MembershipVisibility != nil {
		membershipVisibility = strings.TrimSpace(*input.MembershipVisibility)
	}
	metadata := current.Metadata
	if input.Metadata != nil {
		metadata = targetMetadata(*input.Metadata)
	}
	member, err := scanTargetCollectionMember(tx.QueryRow(ctx, `
		UPDATE target_collection_members
		SET binding_mode = $1,
		    pinned_target_version_id = COALESCE($2, pinned_target_version_id),
		    pinned_snapshot_id = COALESCE($3, pinned_snapshot_id),
		    membership_visibility = $4,
		    role = $5,
		    sort_order = $6,
		    display_name_override = COALESCE($7, display_name_override),
		    metadata = $8,
		    valid_from = COALESCE($9, valid_from),
		    valid_until = COALESCE($10, valid_until)
		WHERE id = $11 AND collection_id = $12 AND removed_at IS NULL
		RETURNING `+targetCollectionMemberColumnsSQL(""),
		bindingMode, input.PinnedTargetVersionID, input.PinnedSnapshotID,
		membershipVisibility, role, sortOrder, input.DisplayNameOverride, metadata,
		input.ValidFrom, input.ValidUntil, memberID, collectionID,
	))
	if err != nil {
		return nil, fmt.Errorf("update target collection member: %w", err)
	}
	if err := rebuildTargetCollectionMemberReverseIndexTx(ctx, tx, member.ID); err != nil {
		return nil, err
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, collectionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update target collection member: %w", err)
	}
	return member, nil
}

func (db *DB) RemoveTargetCollectionMember(ctx context.Context, userID, collectionID, memberID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin remove target collection member: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := db.requireTargetCollectionMemberManagerTx(ctx, tx, collectionID, userID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE target_collection_members
		SET removed_at = COALESCE(removed_at, NOW())
		WHERE id = $1 AND collection_id = $2 AND removed_at IS NULL
	`, memberID, collectionID)
	if err != nil {
		return fmt.Errorf("remove target collection member: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTargetNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM target_collection_member_reverse_index WHERE collection_member_id = $1`, memberID); err != nil {
		return err
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, collectionID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func rebuildTargetCollectionMemberReverseIndexTx(ctx context.Context, tx pgx.Tx, collectionMemberID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM target_collection_member_reverse_index WHERE collection_member_id = $1`, collectionMemberID); err != nil {
		return fmt.Errorf("delete collection member reverse index: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO target_collection_member_reverse_index (
			member_kind, member_id, collection_id, collection_member_id, contributes_bounds
		)
		SELECT member_kind, member_id, collection_id, id,
		       member_kind IN ('course', 'place', 'region', 'collection')
		FROM target_collection_members
		WHERE id = $1
		  AND removed_at IS NULL
		  AND member_id IS NOT NULL
		  AND member_kind <> 'external_ref'
	`, collectionMemberID); err != nil {
		return fmt.Errorf("rebuild collection member reverse index: %w", err)
	}
	return nil
}

func rebuildCollectionsForMemberSourceTx(ctx context.Context, tx pgx.Tx, memberKind, memberID string) error {
	return rebuildTargetCollectionSummariesTx(ctx, tx, `id IN (
		SELECT collection_id
		FROM target_collection_member_reverse_index
		WHERE member_kind = $1
		  AND member_id = $2
	)`, memberKind, memberID)
}

// RebuildOwnedTargetCollectionSummariesTx rebuilds the summaries of all
// collections of a user.
func RebuildOwnedTargetCollectionSummariesTx(ctx context.Context, tx pgx.Tx, userID string) error {
	return rebuildTargetCollectionSummariesTx(ctx, tx, `owner_user_id = $1`, userID)
}

// rebuildTargetCollectionSummariesTx rebuilds the summaries of the collections
// that match the condition, in ID order so that transactions do not block each
// other.
func rebuildTargetCollectionSummariesTx(ctx context.Context, tx pgx.Tx, condition string, args ...any) error {
	rows, err := tx.Query(ctx, `SELECT id FROM target_collections WHERE `+condition+` ORDER BY id`, args...)
	if err != nil {
		return fmt.Errorf("load collections to rebuild: %w", err)
	}
	collectionIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("load collections to rebuild: %w", err)
	}
	for _, collectionID := range collectionIDs {
		if err := rebuildTargetCollectionSummaryTx(ctx, tx, collectionID); err != nil {
			return err
		}
	}
	return nil
}

// rebuildTargetCollectionSummaryTx stores what depends on the collection, its
// membership and the outline of its public places and regions. Members that
// belong to a deleted account are left out, unless the collection itself does:
// then only its owner and administrators see it, with all members. The counting
// refresh calls this when an account is deleted or restored.
func rebuildTargetCollectionSummaryTx(ctx context.Context, tx pgx.Tx, collectionID string) error {
	// Changes of the collection hold its row before they get here, and storing
	// the summary needs it too. So the row comes before the summary's lock.
	if _, err := tx.Exec(ctx, `SELECT FROM target_collections WHERE id = $1 FOR KEY SHARE`, collectionID); err != nil {
		return fmt.Errorf("lock collection of the summary: %w", err)
	}
	if err := lockTargetSummaryTx(ctx, tx, "target_collection_summary:"+collectionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM target_collection_summary_projection WHERE collection_id = $1`, collectionID); err != nil {
		return fmt.Errorf("delete collection summary projection: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		WITH active_members AS (
			SELECT *
			FROM target_collection_members
			WHERE collection_id = $1
			  AND removed_at IS NULL
			  AND (`+targetKeptSQL("target_collection_members.member_kind", "target_collection_members.member_id")+`
			       OR NOT `+targetKeptSQL("'collection'", "$1::uuid")+`)
		),
		member_geoms AS (
			SELECT p.geom
			FROM active_members m
			JOIN target_places p ON m.member_kind = 'place' AND p.id = m.member_id
			WHERE `+publishedCollectionMemberSQL("m")+`
			UNION ALL
			SELECT r.geom
			FROM active_members m
			JOIN target_regions r ON m.member_kind = 'region' AND r.id = m.member_id
			WHERE `+publishedCollectionMemberSQL("m")+`
		),
			member_counts AS (
				SELECT COUNT(*)::int AS owner_member_count FROM active_members
			),
			owner_counts_by_kind AS (
				SELECT COALESCE(jsonb_object_agg(member_kind, member_count ORDER BY member_kind), '{}'::jsonb) AS counts
				FROM (
					SELECT member_kind, COUNT(*)::int AS member_count
					FROM active_members
					GROUP BY member_kind
				) grouped
			),
			owner_counts_by_role AS (
				SELECT COALESCE(jsonb_object_agg(role_key, member_count ORDER BY role_key), '{}'::jsonb) AS counts
				FROM (
					SELECT COALESCE(NULLIF(role, ''), 'member') AS role_key, COUNT(*)::int AS member_count
					FROM active_members
					GROUP BY COALESCE(NULLIF(role, ''), 'member')
				) grouped
			),
			bounds AS (
				SELECT CASE WHEN COUNT(*) = 0 THEN NULL ELSE ST_Envelope(ST_Collect(geom)) END AS geom
				FROM member_geoms
			)
			INSERT INTO target_collection_summary_projection (
				collection_id, owner_user_id, lifecycle_owner_kind, lifecycle_owner_ref,
				name, collection_kind, visibility, access_scope_id, bounds,
				owner_member_count,
				owner_counts_by_kind, owner_counts_by_role,
				updated_at, archived_at
			)
			SELECT
				c.id, c.owner_user_id, c.lifecycle_owner_kind, c.lifecycle_owner_ref,
				c.name, c.collection_kind, c.visibility, c.access_scope_id, b.geom,
				mc.owner_member_count,
				ock.counts, ocr.counts,
				c.updated_at, c.archived_at
			FROM target_collections c
			CROSS JOIN bounds b
			CROSS JOIN member_counts mc
			CROSS JOIN owner_counts_by_kind ock
			CROSS JOIN owner_counts_by_role ocr
			WHERE c.id = $1
			  AND c.archived_at IS NULL
			ON CONFLICT (collection_id) DO UPDATE SET
			owner_user_id = EXCLUDED.owner_user_id,
			lifecycle_owner_kind = EXCLUDED.lifecycle_owner_kind,
			lifecycle_owner_ref = EXCLUDED.lifecycle_owner_ref,
			name = EXCLUDED.name,
			collection_kind = EXCLUDED.collection_kind,
			visibility = EXCLUDED.visibility,
			access_scope_id = EXCLUDED.access_scope_id,
				bounds = EXCLUDED.bounds,
				owner_member_count = EXCLUDED.owner_member_count,
				owner_counts_by_kind = EXCLUDED.owner_counts_by_kind,
				owner_counts_by_role = EXCLUDED.owner_counts_by_role,
				updated_at = EXCLUDED.updated_at,
				archived_at = EXCLUDED.archived_at
	`, collectionID); err != nil {
		return fmt.Errorf("rebuild collection summary projection: %w", err)
	}
	return nil
}

func (db *DB) CanEditTarget(ctx context.Context, userID, targetKind, targetID, permission string) (bool, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(targetKind) == "" || strings.TrimSpace(targetID) == "" {
		return false, nil
	}
	if err := validateGovernancePermissions("user", []string{permission}); err != nil {
		return false, err
	}
	table := ""
	switch strings.TrimSpace(targetKind) {
	case "place":
		table = "target_places"
	case "region":
		table = "target_regions"
	case "collection":
		table = "target_collections"
	default:
		return false, nil
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM `+table+`
			WHERE id = $1
			  AND owner_user_id = $2
			  AND archived_at IS NULL
		)
	`, targetID, userID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check target owner edit permission: %w", err)
	}
	if exists {
		return true, nil
	}
	targets, err := db.ListGovernanceEffectiveTargets(ctx, model.GovernanceActor{
		ActorType:   "user",
		ActorUserID: &userID,
	}, model.GovernanceEffectiveTargetFilter{
		TargetKind: targetKind,
		TargetID:   targetID,
		Permission: permission,
		Limit:      1,
	})
	if err != nil {
		return false, err
	}
	return len(targets) > 0, nil
}

func targetCollectionUpdatePermissions(input model.TargetCollectionUpdate) []string {
	var permissions []string
	if input.Name != nil || input.Description != nil || input.CollectionKind != nil ||
		input.DisplayStyle != nil || input.DefaultSort != nil || input.Metadata != nil {
		permissions = append(permissions, "edit_metadata")
	}
	if input.ExternalRefKind != nil || input.ExternalRefID != nil || input.ExternalRef != nil || input.ExternalRefVisibility != nil {
		permissions = append(permissions, "link_external_refs")
	}
	if input.Visibility != nil || input.AccessScopeID != nil {
		permissions = append(permissions, "publish")
	}
	return uniqueTargetPermissions(permissions)
}

// listTargetCollectionMembers returns the members the viewer sees and how many
// of them the public does not. Whoever manages the collection (ownerView) sees
// all but those of a deleted account; the membership itself stays.
func (db *DB) listTargetCollectionMembers(ctx context.Context, collectionID, userID string, visibleScopes []string, ownerView, isAdmin bool) ([]model.TargetCollectionMember, int, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT `+targetCollectionMemberColumnsSQL("m")+`,
		       COALESCE(CASE
		           WHEN $4::boolean AND ($5::boolean OR `+targetKeptSQL("m.member_kind", "m.member_id")+`) THEN true
		           WHEN m.membership_visibility = 'owner_only' THEN false
		           WHEN m.member_id IS NULL THEN m.membership_visibility = 'public_safe'
		           WHEN m.member_kind IN ('place', 'region') THEN (
		               obj.object_id IS NOT NULL
		               AND `+visibleTargetObjectSQL("obj", "$2::uuid", "false", "false", "$3::uuid[]")+`
		           )
		           WHEN m.member_kind = 'collection' THEN (
		               child.collection_id IS NOT NULL
		               AND `+visibleTargetCollectionSQL("child", "$2::uuid", "false", "false", "$3::uuid[]")+`
		           )
		           WHEN m.member_kind = 'course' THEN (
		               course.id IS NOT NULL
		               AND `+readableSegmentSQL("course", "$2::uuid", "false", "false", "$3::uuid[]")+`
		           )
		           WHEN m.member_kind = 'route_publication' THEN (
		               publication.id IS NOT NULL
		               AND publication.retired_at IS NULL
		               AND (
		                   publication.actor_user_id = $2::uuid
		                   OR `+readableSegmentSQL("publication_course", "$2::uuid", "false", "false", "$3::uuid[]")+`
		               )
		           )
		           WHEN m.member_kind = 'privacy_zone' THEN privacy_zone.id IS NOT NULL
		           WHEN m.member_kind = 'tag_zone' THEN tag_zone.id IS NOT NULL
		           WHEN m.member_kind = 'external_ref' THEN m.membership_visibility = 'public_safe'
		           ELSE false
		       END, false) AS viewer_visible,
		       `+publicCollectionMemberSQL("m")+` AS public_visible
		FROM target_collection_members m
		LEFT JOIN target_object_search_projection obj
		  ON m.member_kind IN ('place', 'region')
		 AND obj.object_kind = m.member_kind
		 AND obj.object_id = m.member_id
		 AND obj.archived_at IS NULL
		LEFT JOIN target_collection_summary_projection child
		  ON m.member_kind = 'collection'
		 AND child.collection_id = m.member_id
		 AND child.archived_at IS NULL
		LEFT JOIN segments course
		  ON m.member_kind = 'course'
		 AND course.id = m.member_id
		LEFT JOIN route_course_publications publication
		  ON m.member_kind = 'route_publication'
		 AND publication.id = m.member_id
		LEFT JOIN segments publication_course
		  ON publication_course.id = publication.course_segment_id
		LEFT JOIN user_privacy_zones privacy_zone
		  ON m.member_kind = 'privacy_zone'
		 AND privacy_zone.id = m.member_id
		 AND privacy_zone.user_id = $2::uuid
		LEFT JOIN tag_zones tag_zone
		  ON m.member_kind = 'tag_zone'
		 AND tag_zone.id = m.member_id
		LEFT JOIN tags tag_owner
		  ON tag_owner.id = tag_zone.tag_id
		 AND tag_owner.user_id = $2::uuid
		WHERE m.collection_id = $1
		  AND m.removed_at IS NULL
		  AND (m.member_kind <> 'tag_zone' OR tag_owner.id IS NOT NULL OR $4::boolean)
		ORDER BY m.sort_order, m.added_at, m.id
	`, collectionID, userArg, visibleScopes, ownerView, isAdmin)
	if err != nil {
		return nil, 0, fmt.Errorf("list target collection members: %w", err)
	}
	defer rows.Close()
	var out []model.TargetCollectionMember
	hidden := 0
	for rows.Next() {
		member, visible, publicVisible, err := scanTargetCollectionMemberVisibility(rows)
		if err != nil {
			return nil, 0, err
		}
		if !visible {
			continue
		}
		if ownerView && member.MemberKind != "external_ref" && !publicVisible {
			hidden++
		}
		out = append(out, member)
	}
	return out, hidden, rows.Err()
}

func targetObjectVisibleByProjection(ctx context.Context, db *DB, kind, id, userID string, seesDeleted bool, visibleScopes []string) (bool, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM target_object_search_projection obj
			WHERE obj.object_kind = $1
			  AND obj.object_id = $2
			  AND obj.archived_at IS NULL
			  AND `+visibleTargetObjectSQL("obj", "$3::uuid", "false", "$5::boolean", "$4::uuid[]")+`
		)
	`, kind, id, userArg, visibleScopes, seesDeleted).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func targetCollectionVisibleBySummary(ctx context.Context, db *DB, id, userID string, seesDeleted bool, visibleScopes []string) (bool, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM target_collection_summary_projection c
			WHERE c.collection_id = $1
			  AND c.archived_at IS NULL
			  AND `+visibleTargetCollectionSQL("c", "$2::uuid", "false", "$4::boolean", "$3::uuid[]")+`
		)
	`, id, userArg, visibleScopes, seesDeleted).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func targetCourseVisible(ctx context.Context, db *DB, id, userID string, seesDeleted bool, visibleScopes []string) (bool, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM segments s
			WHERE s.id = $1
			  AND `+readableSegmentSQL("s", "$2::uuid", "false", "$4::boolean", "$3::uuid[]")+`
		)
	`, id, userArg, visibleScopes, seesDeleted).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func targetRoutePublicationVisible(ctx context.Context, db *DB, id, userID string, seesDeleted bool, visibleScopes []string) (bool, error) {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM route_course_publications rcp
			JOIN segments s ON s.id = rcp.course_segment_id
			WHERE rcp.id = $1
			  AND rcp.retired_at IS NULL
			  AND (
				rcp.actor_user_id = $2::uuid
				OR `+readableSegmentSQL("s", "$2::uuid", "false", "$4::boolean", "$3::uuid[]")+`
			  )
		)
	`, id, userArg, visibleScopes, seesDeleted).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

func (db *DB) validateTargetCollectionMemberVisibleTx(ctx context.Context, tx pgx.Tx, userID, memberKind string, memberID *string) error {
	if memberKind == "external_ref" {
		return nil
	}
	if memberID == nil {
		return fmt.Errorf("%w: member id is required", ErrTargetValidation)
	}
	scopes, err := db.ResolveVisibleAccessScopes(ctx, userID, false, nil, nil)
	if err != nil {
		return err
	}
	var exists bool
	switch memberKind {
	case "place":
		exists, err = targetObjectVisibleByProjection(ctx, db, "place", *memberID, userID, false, scopes)
	case "region":
		exists, err = targetObjectVisibleByProjection(ctx, db, "region", *memberID, userID, false, scopes)
	case "collection":
		exists, err = targetCollectionVisibleBySummary(ctx, db, *memberID, userID, false, scopes)
	case "course":
		exists, err = targetCourseVisible(ctx, db, *memberID, userID, false, scopes)
	case "route_publication":
		exists, err = targetRoutePublicationVisible(ctx, db, *memberID, userID, false, scopes)
	case "privacy_zone":
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_privacy_zones WHERE id = $1 AND user_id = $2)`, *memberID, userID).Scan(&exists); err != nil {
			return err
		}
	case "tag_zone":
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tag_zones z JOIN tags t ON t.id = z.tag_id WHERE z.id = $1 AND t.user_id = $2)`, *memberID, userID).Scan(&exists); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%w: unsupported member kind %q", ErrTargetValidation, memberKind)
	}
	if err != nil {
		return err
	}
	if !exists {
		return ErrTargetNotFound
	}
	return nil
}

func rejectRecursiveCollectionMemberTx(ctx context.Context, tx pgx.Tx, collectionID, memberKind string, memberID *string) error {
	if memberKind != "collection" || memberID == nil {
		return nil
	}
	if *memberID == collectionID {
		return fmt.Errorf("%w: collection cannot contain itself", ErrTargetValidation)
	}
	var cycle bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM target_collection_members
			WHERE collection_id = $1
			  AND member_kind = 'collection'
			  AND member_id = $2
			  AND removed_at IS NULL
		)
	`, *memberID, collectionID).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return fmt.Errorf("%w: recursive collection membership is not allowed", ErrTargetValidation)
	}
	return nil
}

func assertTargetCollectionOwnerTx(ctx context.Context, tx pgx.Tx, collectionID, userID string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM target_collections
			WHERE id = $1
			  AND owner_user_id = $2
			  AND archived_at IS NULL
		)
	`, collectionID, strings.TrimSpace(userID)).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrTargetNotFound
	}
	return nil
}

func (db *DB) requireTargetCollectionMemberManagerTx(ctx context.Context, tx pgx.Tx, collectionID, userID string) error {
	if err := assertTargetCollectionOwnerTx(ctx, tx, collectionID, userID); err == nil {
		return nil
	} else if !errors.Is(err, ErrTargetNotFound) {
		return err
	}
	canEdit, err := db.CanEditTarget(ctx, userID, "collection", collectionID, "manage_members")
	if err != nil {
		return err
	}
	if !canEdit {
		return ErrTargetNotFound
	}
	return nil
}

func targetCollectionVisibilityWhere(alias string, params model.ListTargetCollectionsParams) ([]any, string) {
	var userArg any
	if strings.TrimSpace(params.UserID) != "" {
		userArg = strings.TrimSpace(params.UserID)
	}
	args := []any{userArg, params.IsAdmin, params.VisibleAccessScopeIDs}
	visible := visibleTargetCollectionSQL(alias, "$1::uuid", "$2::boolean", "$2::boolean", "$3::uuid[]")
	return args, targetVisibilityModeSQL(alias, params.VisibilityMode, visible)
}

func redactTargetCollectionForViewer(collection *model.TargetCollection, params model.ListTargetCollectionsParams) {
	if targetObjectCanSeeExternalRef(collection.OwnerUserID, collection.Visibility, collection.ExternalRefVisibility, params.UserID, params.IsAdmin, collection.EffectivePermissions) {
		return
	}
	collection.ExternalRefKind = nil
	collection.ExternalRefID = nil
	collection.ExternalRef = nil
}

func redactTargetCollectionSummaryForViewer(summary *model.TargetCollectionSummary, params model.ListTargetCollectionsParams) {
	if targetCollectionOwnerOrPermissionManagementView(summary.OwnerUserID, summary.EffectivePermissions, params.UserID, params.IsAdmin) {
		return
	}
	summary.OwnerMemberCount = summary.PublicMemberCount
	summary.OwnerCountsByKind = summary.PublicCountsByKind
	summary.OwnerCountsByRole = summary.PublicCountsByRole
}

func targetCollectionManagementView(collection *model.TargetCollection, userID string, isAdmin bool) bool {
	if collection == nil {
		return false
	}
	return targetCollectionOwnerOrPermissionManagementView(collection.OwnerUserID, collection.EffectivePermissions, userID, isAdmin)
}

func targetCollectionOwnerOrPermissionManagementView(ownerUserID *string, effectivePermissions []string, userID string, isAdmin bool) bool {
	if isAdmin {
		return true
	}
	trimmedUserID := strings.TrimSpace(userID)
	if trimmedUserID != "" && ownerUserID != nil && *ownerUserID == trimmedUserID {
		return true
	}
	return slices.Contains(effectivePermissions, "manage_members")
}

func targetCollectionColumnsSQL(alias string) string {
	prefix := targetColumnPrefix(alias)
	return prefix + `id, ` + prefix + `owner_user_id, ` + prefix + `lifecycle_owner_kind, ` + prefix + `lifecycle_owner_ref,
		` + prefix + `name, ` + prefix + `description, ` + prefix + `collection_kind,
		` + prefix + `visibility, ` + prefix + `access_scope_id, ` + prefix + `display_style,
		` + prefix + `default_sort, ` + prefix + `origin_key, ` + prefix + `external_ref_kind,
		` + prefix + `external_ref_id, ` + prefix + `external_ref, ` + prefix + `external_ref_visibility,
		` + prefix + `metadata, ` + prefix + `created_by, ` + prefix + `created_at,
		` + prefix + `updated_at, ` + prefix + `archived_at`
}

func targetCollectionMemberColumnsSQL(alias string) string {
	prefix := targetColumnPrefix(alias)
	return prefix + `id, ` + prefix + `collection_id, ` + prefix + `member_kind,
		` + prefix + `member_id, ` + prefix + `member_ref, ` + prefix + `binding_mode,
		` + prefix + `pinned_target_version_id, ` + prefix + `pinned_snapshot_id,
		` + prefix + `member_owner_scope, ` + prefix + `member_visibility_snapshot,
		` + prefix + `membership_visibility, ` + prefix + `origin_key, ` + prefix + `role,
		` + prefix + `sort_order, ` + prefix + `display_name_override, ` + prefix + `metadata,
		` + prefix + `valid_from, ` + prefix + `valid_until, ` + prefix + `added_by,
		` + prefix + `added_at, ` + prefix + `removed_at`
}

func scanTargetCollection(row pgx.Row) (*model.TargetCollection, error) {
	var collection model.TargetCollection
	if err := row.Scan(
		&collection.ID, &collection.OwnerUserID, &collection.LifecycleOwnerKind, &collection.LifecycleOwnerRef,
		&collection.Name, &collection.Description, &collection.CollectionKind,
		&collection.Visibility, &collection.AccessScopeID, &collection.DisplayStyle,
		&collection.DefaultSort, &collection.OriginKey, &collection.ExternalRefKind,
		&collection.ExternalRefID, &collection.ExternalRef, &collection.ExternalRefVisibility,
		&collection.Metadata, &collection.CreatedBy, &collection.CreatedAt,
		&collection.UpdatedAt, &collection.ArchivedAt,
	); err != nil {
		return nil, err
	}
	return &collection, nil
}

func scanTargetCollectionWithEffectivePermissions(row pgx.Row) (*model.TargetCollection, error) {
	var collection model.TargetCollection
	if err := row.Scan(
		&collection.ID, &collection.OwnerUserID, &collection.LifecycleOwnerKind, &collection.LifecycleOwnerRef,
		&collection.Name, &collection.Description, &collection.CollectionKind,
		&collection.Visibility, &collection.AccessScopeID, &collection.DisplayStyle,
		&collection.DefaultSort, &collection.OriginKey, &collection.ExternalRefKind,
		&collection.ExternalRefID, &collection.ExternalRef, &collection.ExternalRefVisibility,
		&collection.Metadata, &collection.CreatedBy, &collection.CreatedAt,
		&collection.UpdatedAt, &collection.ArchivedAt, &collection.EffectivePermissions,
	); err != nil {
		return nil, err
	}
	return &collection, nil
}

func scanTargetCollectionMember(row pgx.Row) (*model.TargetCollectionMember, error) {
	var member model.TargetCollectionMember
	if err := row.Scan(
		&member.ID, &member.CollectionID, &member.MemberKind,
		&member.MemberID, &member.MemberRef, &member.BindingMode,
		&member.PinnedTargetVersionID, &member.PinnedSnapshotID,
		&member.MemberOwnerScope, &member.MemberVisibilitySnapshot,
		&member.MembershipVisibility, &member.OriginKey, &member.Role,
		&member.SortOrder, &member.DisplayNameOverride, &member.Metadata,
		&member.ValidFrom, &member.ValidUntil, &member.AddedBy,
		&member.AddedAt, &member.RemovedAt,
	); err != nil {
		return nil, err
	}
	return &member, nil
}

func scanTargetCollectionMemberVisibility(row pgx.Row) (model.TargetCollectionMember, bool, bool, error) {
	var member model.TargetCollectionMember
	var viewerVisible bool
	var publicVisible bool
	if err := row.Scan(
		&member.ID, &member.CollectionID, &member.MemberKind,
		&member.MemberID, &member.MemberRef, &member.BindingMode,
		&member.PinnedTargetVersionID, &member.PinnedSnapshotID,
		&member.MemberOwnerScope, &member.MemberVisibilitySnapshot,
		&member.MembershipVisibility, &member.OriginKey, &member.Role,
		&member.SortOrder, &member.DisplayNameOverride, &member.Metadata,
		&member.ValidFrom, &member.ValidUntil, &member.AddedBy,
		&member.AddedAt, &member.RemovedAt,
		&viewerVisible, &publicVisible,
	); err != nil {
		return model.TargetCollectionMember{}, false, false, err
	}
	return member, viewerVisible, publicVisible, nil
}

func targetDisplayStyle(value string) string {
	return targetDefault(value, "map_list")
}

func targetDefaultSort(value string) string {
	return targetDefault(value, "manual")
}

func targetDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return strings.TrimSpace(value)
}
