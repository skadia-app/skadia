package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) CreateGovernanceScope(ctx context.Context, userID string, input model.GovernanceScopeCreate) (*model.GovernanceScope, error) {
	return db.CreateGovernanceScopeAsActor(ctx, userID, false, input)
}

func (db *DB) CreateGovernanceScopeAsActor(ctx context.Context, userID string, isAdmin bool, input model.GovernanceScopeCreate) (*model.GovernanceScope, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, fmt.Errorf("%w: user is required", ErrTargetValidation)
	}
	kind := targetDefault(input.Kind, "user_space")
	ownerScope := targetDefault(input.OwnerScope, defaultGovernanceOwnerScope(kind))
	ownerRef := input.OwnerRef
	ownerUserID := &userID
	if ownerScope != "user" {
		ownerUserID = nil
	}
	if err := db.validateGovernanceScopeCreate(ctx, userID, isAdmin, kind, ownerScope, ownerRef, input); err != nil {
		return nil, err
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create governance scope: %w", err)
	}
	defer tx.Rollback(ctx)
	scope, err := scanGovernanceScope(tx.QueryRow(ctx, `
		INSERT INTO governance_scopes (
			kind, anchor_target_kind, anchor_target_id, anchor_collection_id,
			owner_scope, owner_user_id, owner_ref, visibility, origin_key,
			metadata, valid_from, valid_until, created_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		RETURNING `+governanceScopeColumnsSQL(""),
		kind, input.AnchorTargetKind, input.AnchorTargetID, input.AnchorCollectionID,
		ownerScope, ownerUserID, ownerRef, targetVisibilityOrDefault(input.Visibility),
		targetOriginKey(input.OriginKey), targetMetadata(input.Metadata), input.ValidFrom, input.ValidUntil, userID,
	))
	if err != nil {
		return nil, fmt.Errorf("insert governance scope: %w", err)
	}
	ownerRole, err := scanGovernanceActorRole(tx.QueryRow(ctx, `
		INSERT INTO governance_actor_roles (
			scope_id, actor_type, actor_user_id, actor_ref, role, permissions,
			public_credit, valid_from, valid_until, created_by, metadata
		)
		VALUES ($1, 'user', $2, NULL, 'owner', $3, 'hidden', $4, $5, $2, '{}'::jsonb)
		RETURNING `+governanceActorRoleColumnsSQL(""),
		scope.ID, userID, governanceOwnerPermissions(), input.ValidFrom, input.ValidUntil,
	))
	if err != nil {
		return nil, fmt.Errorf("insert initial governance owner role: %w", err)
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_scope", scope.ID, nil, nil, &scope.ID, userID, "create_governance_scope", nil, scope); err != nil {
		return nil, err
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_actor_role", ownerRole.ID, nil, nil, &scope.ID, userID, "add_governance_role", nil, ownerRole); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create governance scope: %w", err)
	}
	return scope, nil
}

func (db *DB) validateGovernanceScopeCreate(ctx context.Context, userID string, isAdmin bool, kind, ownerScope string, ownerRef *string, input model.GovernanceScopeCreate) error {
	if err := validateGovernanceOwner(kind, ownerScope, ownerRef); err != nil {
		return err
	}
	switch kind {
	case "user_space":
		if input.AnchorTargetKind != nil || input.AnchorTargetID != nil || input.AnchorCollectionID != nil {
			return fmt.Errorf("%w: user-space governance scopes cannot be anchored", ErrTargetValidation)
		}
		return nil
	case "collection_scope":
		if input.AnchorCollectionID == nil || strings.TrimSpace(*input.AnchorCollectionID) == "" {
			return fmt.Errorf("%w: collection governance scopes require anchor_collection_id", ErrTargetValidation)
		}
		if input.AnchorTargetKind != nil || input.AnchorTargetID != nil {
			return fmt.Errorf("%w: collection governance scopes cannot use target anchors", ErrTargetValidation)
		}
		if isAdmin {
			return nil
		}
		ok, err := db.userCanManageGovernanceBindingTarget(ctx, userID, "collection", *input.AnchorCollectionID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTargetNotFound
		}
		return nil
	case "region_scope":
		if input.AnchorTargetKind == nil || strings.TrimSpace(*input.AnchorTargetKind) != "region" || input.AnchorTargetID == nil || strings.TrimSpace(*input.AnchorTargetID) == "" {
			return fmt.Errorf("%w: region governance scopes require a region target anchor", ErrTargetValidation)
		}
		if input.AnchorCollectionID != nil {
			return fmt.Errorf("%w: region governance scopes cannot use collection anchors", ErrTargetValidation)
		}
		if isAdmin {
			return nil
		}
		ok, err := db.userCanManageGovernanceBindingTarget(ctx, userID, "region", *input.AnchorTargetID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTargetNotFound
		}
		return nil
	case "organization", "system_scope":
		if !isAdmin {
			return ErrTargetNotFound
		}
		if input.AnchorTargetKind != nil || input.AnchorTargetID != nil || input.AnchorCollectionID != nil {
			return fmt.Errorf("%w: organization and system governance scopes cannot use target anchors", ErrTargetValidation)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported governance scope kind %q", ErrTargetValidation, kind)
	}
}

func validateGovernanceOwner(kind, ownerScope string, ownerRef *string) error {
	hasOwnerRef := ownerRef != nil && strings.TrimSpace(*ownerRef) != ""
	switch kind {
	case "user_space", "collection_scope", "region_scope":
		if ownerScope != "user" {
			return fmt.Errorf("%w: %s governance scopes require user owner_scope", ErrTargetValidation, kind)
		}
		if hasOwnerRef {
			return fmt.Errorf("%w: user-owned governance scopes cannot set owner_ref", ErrTargetValidation)
		}
	case "organization":
		if ownerScope != "shared" && ownerScope != "global" {
			return fmt.Errorf("%w: organization governance scopes require shared or global owner_scope", ErrTargetValidation)
		}
		if !hasOwnerRef {
			return fmt.Errorf("%w: organization governance scopes require owner_ref", ErrTargetValidation)
		}
	case "system_scope":
		if ownerScope != "system" {
			return fmt.Errorf("%w: system governance scopes require system owner_scope", ErrTargetValidation)
		}
		if !hasOwnerRef {
			return fmt.Errorf("%w: system governance scopes require owner_ref", ErrTargetValidation)
		}
	}
	return nil
}

func defaultGovernanceOwnerScope(kind string) string {
	if strings.TrimSpace(kind) == "system_scope" {
		return "system"
	}
	return "user"
}

func governanceOwnerPermissions() []string {
	return []string{
		"edit_metadata",
		"edit_geometry",
		"publish",
		"hide_or_archive",
		"disable_leaderboard",
		"disable_gps_download",
		"manage_reports",
		"manage_events",
		"resolve_claims",
		"manage_members",
		"manage_roles",
		"link_external_refs",
	}
}

// ListGovernanceScopes returns the scopes in which the user has a role. Those of
// a deleted account are left to administrators.
func (db *DB) ListGovernanceScopes(ctx context.Context, userID string, isAdmin bool, filter model.GovernanceScopeFilter) ([]model.GovernanceScope, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" && !isAdmin {
		return nil, fmt.Errorf("%w: user is required", ErrTargetValidation)
	}
	args := []any{userID, isAdmin}
	query := `
		SELECT ` + governanceScopeColumnsSQL("s") + `
		FROM governance_scopes s
		WHERE s.archived_at IS NULL
		  AND (
			$2::boolean
			OR ` + noDeletedAccountSQL("s.owner_user_id") + ` AND ` + governanceUserRoleSQL("s", "$1::uuid", false) + `
		  )`
	if strings.TrimSpace(filter.Kind) != "" {
		args = append(args, strings.TrimSpace(filter.Kind))
		query += fmt.Sprintf(" AND s.kind = $%d", len(args))
	}
	if strings.TrimSpace(filter.AnchorTargetKind) != "" {
		args = append(args, strings.TrimSpace(filter.AnchorTargetKind))
		query += fmt.Sprintf(" AND s.anchor_target_kind = $%d", len(args))
	}
	if strings.TrimSpace(filter.AnchorTargetID) != "" {
		args = append(args, strings.TrimSpace(filter.AnchorTargetID))
		query += fmt.Sprintf(" AND s.anchor_target_id = $%d", len(args))
	}
	if strings.TrimSpace(filter.AnchorCollectionID) != "" {
		args = append(args, strings.TrimSpace(filter.AnchorCollectionID))
		query += fmt.Sprintf(" AND s.anchor_collection_id = $%d", len(args))
	}
	if strings.TrimSpace(filter.OwnerScope) != "" {
		args = append(args, strings.TrimSpace(filter.OwnerScope))
		query += fmt.Sprintf(" AND s.owner_scope = $%d", len(args))
	}
	query += fmt.Sprintf(" ORDER BY s.created_at DESC, s.id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, targetLimit(filter.Limit), targetOffset(filter.Offset))

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list governance scopes: %w", err)
	}
	defer rows.Close()
	var out []model.GovernanceScope
	for rows.Next() {
		scope, err := scanGovernanceScope(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *scope)
	}
	return out, rows.Err()
}

func (db *DB) GetGovernanceScope(ctx context.Context, userID string, isAdmin bool, scopeID string) (*model.GovernanceScope, error) {
	userID = strings.TrimSpace(userID)
	scopeID = strings.TrimSpace(scopeID)
	if scopeID == "" || (userID == "" && !isAdmin) {
		return nil, fmt.Errorf("%w: user and scope are required", ErrTargetValidation)
	}
	scope, err := scanGovernanceScope(db.Pool.QueryRow(ctx, `
		SELECT `+governanceScopeColumnsSQL("s")+`
		FROM governance_scopes s
		WHERE s.id = $1
		  AND s.archived_at IS NULL
		  AND (
			$3::boolean
			OR `+noDeletedAccountSQL("s.owner_user_id")+` AND `+governanceUserRoleSQL("s", "$2::uuid", false)+`
		  )
	`, scopeID, userID, isAdmin))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, ErrTargetNotFound
		}
		return nil, fmt.Errorf("get governance scope: %w", err)
	}
	return scope, nil
}

func (db *DB) UpdateGovernanceScope(ctx context.Context, userID, scopeID string, input model.GovernanceScopeUpdate) (*model.GovernanceScope, error) {
	tx, err := db.beginGovernanceChangeTx(ctx, userID, scopeID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	current, err := scanGovernanceScope(tx.QueryRow(ctx, `SELECT `+governanceScopeColumnsSQL("s")+` FROM governance_scopes s WHERE id = $1 FOR UPDATE`, scopeID))
	if err != nil {
		return nil, err
	}
	if governanceEndsLater(current.ValidUntil, input.ValidUntil) || governanceStartsEarlier(current.ValidFrom, input.ValidFrom) {
		ownsScope, err := governanceScopeOwnedByTx(ctx, tx, userID, scopeID)
		if err != nil {
			return nil, err
		}
		if !ownsScope {
			return nil, fmt.Errorf("%w: only the owner of a scope extends its validity period", ErrTargetValidation)
		}
	}
	visibility := current.Visibility
	if input.Visibility != nil {
		visibility = targetVisibilityOrDefault(*input.Visibility)
	}
	metadata := current.Metadata
	if input.Metadata != nil {
		metadata = targetMetadata(*input.Metadata)
	}
	scope, err := scanGovernanceScope(tx.QueryRow(ctx, `
		UPDATE governance_scopes
		SET visibility = $1,
		    metadata = $2,
		    valid_from = COALESCE($3, valid_from),
		    valid_until = COALESCE($4, valid_until),
		    archived_at = COALESCE($5, archived_at)
		WHERE id = $6
		RETURNING `+governanceScopeColumnsSQL(""),
		visibility, metadata, input.ValidFrom, input.ValidUntil, input.ArchivedAt, scopeID,
	))
	if err != nil {
		return nil, err
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_scope", scope.ID, nil, nil, &scope.ID, userID, "update_governance_scope", current, scope); err != nil {
		return nil, err
	}
	if err := rebuildGovernanceActorTargetProjectionTx(ctx, tx, scopeID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return scope, nil
}

func (db *DB) AddGovernanceActorRole(ctx context.Context, userID, scopeID string, input model.GovernanceActorRoleCreate) (*model.GovernanceActorRole, error) {
	tx, err := db.beginGovernanceChangeTx(ctx, userID, scopeID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err := validateGovernancePermissions(input.ActorType, input.Permissions); err != nil {
		return nil, err
	}
	permissions := input.Permissions
	if permissions == nil {
		permissions = []string{}
	}
	ownsScope, err := governanceScopeOwnedByTx(ctx, tx, userID, scopeID)
	if err != nil {
		return nil, err
	}
	if !ownsScope {
		if input.ActorUserID != nil && strings.TrimSpace(*input.ActorUserID) == strings.TrimSpace(userID) {
			return nil, fmt.Errorf("%w: only the owner of the scope gives a role to themselves", ErrTargetValidation)
		}
		if err := requireGovernanceRoleGrantTx(ctx, tx, userID, scopeID, permissions, input.ValidUntil, nil); err != nil {
			return nil, err
		}
	}
	role, err := scanGovernanceActorRole(tx.QueryRow(ctx, `
		INSERT INTO governance_actor_roles (
			scope_id, actor_type, actor_user_id, actor_ref, role, permissions,
			public_credit, valid_from, valid_until, created_by, metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+governanceActorRoleColumnsSQL(""),
		scopeID, strings.TrimSpace(input.ActorType), input.ActorUserID, input.ActorRef,
		targetDefault(input.Role, "viewer"), permissions, targetDefault(input.PublicCredit, "hidden"),
		input.ValidFrom, input.ValidUntil, userID, targetMetadata(input.Metadata),
	))
	if err != nil {
		return nil, fmt.Errorf("insert governance actor role: %w", err)
	}
	if err := rebuildGovernanceActorTargetProjectionTx(ctx, tx, scopeID); err != nil {
		return nil, err
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_actor_role", role.ID, nil, nil, &scopeID, userID, "add_governance_role", nil, role); err != nil {
		return nil, err
	}
	return role, tx.Commit(ctx)
}

func (db *DB) UpdateGovernanceActorRole(ctx context.Context, userID, scopeID, roleID string, input model.GovernanceActorRoleUpdate) (*model.GovernanceActorRole, error) {
	tx, err := db.beginGovernanceChangeTx(ctx, userID, scopeID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if len(input.Permissions) > 0 {
		if err := validateGovernancePermissions("user", input.Permissions); err != nil {
			return nil, err
		}
	}
	current, err := scanGovernanceActorRole(tx.QueryRow(ctx, `SELECT `+governanceActorRoleColumnsSQL("r")+` FROM governance_actor_roles r WHERE id = $1 AND scope_id = $2 FOR UPDATE`, roleID, scopeID))
	if err != nil {
		return nil, err
	}
	roleName := current.Role
	if input.Role != nil {
		roleName = strings.TrimSpace(*input.Role)
	}
	permissions := current.Permissions
	if input.Permissions != nil {
		permissions = input.Permissions
	}
	publicCredit := current.PublicCredit
	if input.PublicCredit != nil {
		publicCredit = strings.TrimSpace(*input.PublicCredit)
	}
	metadata := current.Metadata
	if input.Metadata != nil {
		metadata = targetMetadata(*input.Metadata)
	}
	if err := requireGovernanceRoleChangeTx(ctx, tx, userID, current, permissions, input.ValidUntil); err != nil {
		return nil, err
	}
	role, err := scanGovernanceActorRole(tx.QueryRow(ctx, `
		UPDATE governance_actor_roles
		SET role = $1,
		    permissions = $2,
		    public_credit = $3,
		    valid_from = COALESCE($4, valid_from),
		    valid_until = COALESCE($5, valid_until),
		    revoked_at = COALESCE($6, revoked_at),
		    metadata = $7
		WHERE id = $8 AND scope_id = $9
		RETURNING `+governanceActorRoleColumnsSQL(""),
		roleName, permissions, publicCredit, input.ValidFrom, input.ValidUntil,
		input.RevokedAt, metadata, roleID, scopeID,
	))
	if err != nil {
		return nil, err
	}
	if err := rebuildGovernanceActorTargetProjectionTx(ctx, tx, scopeID); err != nil {
		return nil, err
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_actor_role", role.ID, nil, nil, &scopeID, userID, "update_governance_role", current, role); err != nil {
		return nil, err
	}
	return role, tx.Commit(ctx)
}

func (db *DB) AddGovernanceScopeTargetBinding(ctx context.Context, userID, scopeID string, input model.GovernanceScopeTargetBindingCreate) (*model.GovernanceScopeTargetBinding, error) {
	// Checked before the object as well: without managing the scope, the
	// answer does not depend on the object.
	if err := requireGovernanceScopeManager(ctx, db.Pool, userID, scopeID); err != nil {
		return nil, err
	}
	if err := db.requireGovernanceBindingTargetAuthority(ctx, userID, input.TargetKind, input.TargetID); err != nil {
		return nil, err
	}
	tx, err := db.beginGovernanceChangeTx(ctx, userID, scopeID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	binding, err := scanGovernanceScopeTargetBinding(tx.QueryRow(ctx, `
		INSERT INTO governance_scope_target_bindings (
			scope_id, target_kind, target_id, target_version_id, binding_reason,
			permissions_scope, source, valid_from, valid_until, created_by, metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+governanceScopeTargetBindingColumnsSQL(""),
		scopeID, strings.TrimSpace(input.TargetKind), strings.TrimSpace(input.TargetID),
		input.TargetVersionID, targetDefault(input.BindingReason, "manual_delegation"),
		targetDefault(input.PermissionsScope, "metadata"), targetDefault(input.Source, "owner_assignment"),
		input.ValidFrom, input.ValidUntil, userID, targetMetadata(input.Metadata),
	))
	if err != nil {
		return nil, fmt.Errorf("insert governance target binding: %w", err)
	}
	if err := rebuildGovernanceActorTargetProjectionTx(ctx, tx, scopeID); err != nil {
		return nil, err
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_scope_target_binding", binding.ID, &binding.TargetKind, &binding.TargetID, &scopeID, userID, "add_governance_binding", nil, binding); err != nil {
		return nil, err
	}
	return binding, tx.Commit(ctx)
}

func (db *DB) UpdateGovernanceScopeTargetBinding(ctx context.Context, userID, scopeID, bindingID string, input model.GovernanceScopeTargetBindingUpdate) (*model.GovernanceScopeTargetBinding, error) {
	tx, err := db.beginGovernanceChangeTx(ctx, userID, scopeID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	current, err := scanGovernanceScopeTargetBinding(tx.QueryRow(ctx, `SELECT `+governanceScopeTargetBindingColumnsSQL("b")+` FROM governance_scope_target_bindings b WHERE id = $1 AND scope_id = $2 FOR UPDATE`, bindingID, scopeID))
	if err != nil {
		return nil, err
	}
	permissionsScope := current.PermissionsScope
	if input.PermissionsScope != nil {
		permissionsScope = strings.TrimSpace(*input.PermissionsScope)
	}
	// Whoever manages the scope narrows or ends a binding. Widening it is left
	// to its author and to the owner of the object. Leaving full for another
	// permissions scope narrows; every other change of it counts as widening.
	if (permissionsScope != current.PermissionsScope && current.PermissionsScope != "full") ||
		governanceEndsLater(current.ValidUntil, input.ValidUntil) || governanceStartsEarlier(current.ValidFrom, input.ValidFrom) {
		mayWiden := current.CreatedBy != nil && *current.CreatedBy == strings.TrimSpace(userID)
		if !mayWiden {
			if mayWiden, err = governanceTargetOwnedBy(ctx, tx, userID, current.TargetKind, current.TargetID); err != nil {
				return nil, err
			}
		}
		if !mayWiden {
			return nil, fmt.Errorf("%w: only the author of a binding or the owner of its object widens its permissions scope or validity period", ErrTargetValidation)
		}
	}
	source := current.Source
	if input.Source != nil {
		source = strings.TrimSpace(*input.Source)
	}
	metadata := current.Metadata
	if input.Metadata != nil {
		metadata = targetMetadata(*input.Metadata)
	}
	binding, err := scanGovernanceScopeTargetBinding(tx.QueryRow(ctx, `
		UPDATE governance_scope_target_bindings
		SET target_version_id = COALESCE($1, target_version_id),
		    permissions_scope = $2,
		    source = $3,
		    valid_from = COALESCE($4, valid_from),
		    valid_until = COALESCE($5, valid_until),
		    revoked_at = COALESCE($6, revoked_at),
		    metadata = $7
		WHERE id = $8 AND scope_id = $9
		RETURNING `+governanceScopeTargetBindingColumnsSQL(""),
		input.TargetVersionID, permissionsScope, source, input.ValidFrom,
		input.ValidUntil, input.RevokedAt, metadata, bindingID, scopeID,
	))
	if err != nil {
		return nil, err
	}
	if err := rebuildGovernanceActorTargetProjectionTx(ctx, tx, scopeID); err != nil {
		return nil, err
	}
	if err := writeTargetChangeEventTx(ctx, tx, "governance_scope_target_binding", binding.ID, &binding.TargetKind, &binding.TargetID, &scopeID, userID, "update_governance_binding", current, binding); err != nil {
		return nil, err
	}
	return binding, tx.Commit(ctx)
}

// beginGovernanceChangeTx opens the transaction for a change to a scope, its
// roles or its bindings. It takes the derivation lock and then checks that the
// user manages the scope, so that the check holds for the state the change is
// applied to. The caller ends the transaction.
func (db *DB) beginGovernanceChangeTx(ctx context.Context, userID, scopeID string) (pgx.Tx, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	err = lockGovernanceDerivationTx(ctx, tx)
	if err == nil {
		err = requireGovernanceScopeManager(ctx, tx, userID, scopeID)
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// governanceScopeOwnedByTx reports whether the user owns the scope
// (governanceScopeOwnerSQL).
func governanceScopeOwnedByTx(ctx context.Context, tx pgx.Tx, userID, scopeID string) (bool, error) {
	var owns bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(`+governanceScopeOwnerSQL("s")+` = $2::uuid, false)
		FROM governance_scopes s
		WHERE s.id = $1
	`, scopeID, userID).Scan(&owns); err != nil {
		return false, fmt.Errorf("read governance scope owner: %w", err)
	}
	return owns, nil
}

// requireGovernanceRoleGrantTx checks what somebody other than the owner of
// the scope gives with a role: only permissions the owner gave them there
// (governanceGivenByOwnerSQL), never the right to manage roles, and for no
// longer than their own roles last. notAfter is the creation time of the role
// that is changed, or nil for a new one. The derivation applies the same
// rule to the stored roles.
func requireGovernanceRoleGrantTx(ctx context.Context, tx pgx.Tx, userID, scopeID string, permissions []string, validUntil, notAfter *time.Time) error {
	const lastsSQL = `(%s.valid_until IS NULL OR ($4::timestamptz IS NOT NULL AND $4::timestamptz <= %s.valid_until))`
	var permissionsHeld, mayGrant bool
	if err := tx.QueryRow(ctx, `
		SELECT NOT EXISTS (
				SELECT 1
				FROM unnest($3::text[]) AS wanted(permission)
				CROSS JOIN LATERAL `+governanceGivenByOwnerSQL("s", "$2::uuid", "wanted.permission", "COALESCE($5::timestamptz, NOW())")+` given
				WHERE wanted.permission = 'manage_roles'
				   OR NOT given.held
				   OR NOT `+fmt.Sprintf(lastsSQL, "given", "given")+`
		       ),
		       may_grant.held AND `+fmt.Sprintf(lastsSQL, "may_grant", "may_grant")+`
		FROM governance_scopes s
		CROSS JOIN LATERAL `+governanceGivenByOwnerSQL("s", "$2::uuid", "'manage_roles'", "COALESCE($5::timestamptz, NOW())")+` may_grant
		WHERE s.id = $1
	`, scopeID, userID, permissions, validUntil, notAfter).Scan(&permissionsHeld, &mayGrant); err != nil {
		return fmt.Errorf("check governance role grant: %w", err)
	}
	if !permissionsHeld {
		return fmt.Errorf("%w: a role from somebody other than the owner of the scope holds only permissions the owner gave them, without manage_roles, for as long as they hold them", ErrTargetValidation)
	}
	if !mayGrant {
		return fmt.Errorf("%w: a role from somebody other than the owner of the scope ends no later than their own right to manage roles", ErrTargetValidation)
	}
	return nil
}

// requireGovernanceRoleChangeTx checks a change to the role current. The
// owner of the scope changes every role. Anyone else changes the roles they
// gave to others; what the change adds, in permissions or in time, follows
// requireGovernanceRoleGrantTx, and narrowing or ending is free.
func requireGovernanceRoleChangeTx(ctx context.Context, tx pgx.Tx, userID string, current *model.GovernanceActorRole, permissions []string, validUntil *time.Time) error {
	ownsScope, err := governanceScopeOwnedByTx(ctx, tx, userID, current.ScopeID)
	if err != nil || ownsScope {
		return err
	}
	userID = strings.TrimSpace(userID)
	if current.CreatedBy == nil || *current.CreatedBy != userID || (current.ActorUserID != nil && *current.ActorUserID == userID) {
		return fmt.Errorf("%w: only the owner of the scope changes a role that somebody else gave or that is one's own", ErrTargetValidation)
	}
	lasts := current.ValidUntil
	if validUntil != nil {
		lasts = validUntil
	}
	added := permissions
	if !governanceEndsLater(current.ValidUntil, validUntil) {
		// The role does not last longer than it did: only permissions it did
		// not hold need the author's own.
		added = nil
		for _, permission := range permissions {
			if !slices.Contains(current.Permissions, permission) {
				added = append(added, permission)
			}
		}
		if len(added) == 0 {
			return nil
		}
	}
	return requireGovernanceRoleGrantTx(ctx, tx, userID, current.ScopeID, added, lasts, &current.CreatedAt)
}

// lockGovernanceDerivationTx makes changes to scopes, roles and bindings take
// turns with each other, in all processes, until the transaction ends. A
// change can alter rights in other scopes, so one lock covers them all. A
// writer takes it before its first statement, so that all of them wait in the
// same order.
func lockGovernanceDerivationTx(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, LockGovernanceDerivation); err != nil {
		return fmt.Errorf("lock governance derivation: %w", err)
	}
	return nil
}

// rebuildGovernanceActorTargetProjectionTx derives anew who holds which
// rights on the objects bound in the scope. See
// rebuildGovernanceTargetRightsTx.
func rebuildGovernanceActorTargetProjectionTx(ctx context.Context, tx pgx.Tx, scopeID string) error {
	return rebuildGovernanceTargetRightsTx(ctx, tx,
		`SELECT b.target_kind, b.target_id FROM governance_scope_target_bindings b WHERE b.scope_id = $1`, scopeID)
}

// rebuildGovernanceTargetRightsTx derives anew who holds which rights on the
// objects that targetsSQL names with target_kind and target_id. The rights on
// an object depend on all scopes that bind it, so its rows are replaced for
// all of them.
func rebuildGovernanceTargetRightsTx(ctx context.Context, tx pgx.Tx, targetsSQL string, args ...any) error {
	if err := lockGovernanceDerivationTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_actor_target_projection gatp
		USING (`+targetsSQL+`) named
		WHERE gatp.target_kind = named.target_kind AND gatp.target_id = named.target_id
	`, args...); err != nil {
		return fmt.Errorf("delete governance projection: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO governance_actor_target_projection (
			actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id,
			permissions, permissions_scope, valid_from, valid_until
		)
		`+governanceTargetRightsSQL(targetsSQL), args...); err != nil {
		return fmt.Errorf("rebuild governance projection: %w", err)
	}
	return nil
}

// governanceTargetRightsSQL selects the rows of the projection for the objects
// that targetsSQL names.
//
// A role gives its permissions on the objects that the bindings of its scope
// name, while role, binding and scope count. What a role holds depends on who
// gave it. The owner of the scope gives every permission. Anyone else gives
// what the owner gave them in the scope (governanceGivenByOwnerSQL), needs
// the right to manage roles from the owner to do so, and never gives that
// right.
//
// What a binding passes on depends on who made it. The owner of the object
// passes on every permission. Anyone else passes on what the owner's bindings
// give them through roles from the owner of the scope, needs the right to
// manage roles in the same way, and never passes that right on.
//
// A role or binding from somebody other than the owner rests only on roles
// and owner bindings that are older than it: one granted later asks for a new
// role or binding.
//
// The projection has one row for a role holder, scope, object and permissions
// scope. Each permission in it counts for as long as any of its sources does,
// and the row ends with the first of its permissions to end.
//
// The rights on one object do not depend on those on another, so they are
// worked out object by object: the cost grows with the number of objects, not
// with its square. What the owner's bindings give a role holder (authority)
// is kept once for each permission and the time it counts from, and what they
// give the author of a binding (held) is worked out once for each author and
// time of binding, not once for each right that is passed on.
func governanceTargetRightsSQL(targetsSQL string) string {
	const key = `actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id, permissions_scope`
	return `
		SELECT rights.*
		FROM (SELECT DISTINCT target_kind, target_id FROM (` + targetsSQL + `) named) t
		CROSS JOIN LATERAL (
			WITH grants AS (
				SELECT r.actor_type, r.actor_user_id, r.actor_ref, r.scope_id,
				       b.target_kind, b.target_id, b.permissions_scope, p.permission,
				       GREATEST(r.valid_from, b.valid_from, s.valid_from) AS valid_from,
				       LEAST(r.valid_until, b.valid_until, s.valid_until, may_grant.valid_until, given.valid_until) AS valid_until,
				       r.created_at AS granted_at, b.created_at AS bound_at, b.created_by AS bound_by,
				       author.owns_scope AS granted_by_owner,
				       COALESCE(b.created_by = ` + governanceTargetOwnerSQL("b.target_kind", "b.target_id", false) + `, false) AS bound_by_owner
				FROM governance_scope_target_bindings b
				JOIN governance_scopes s ON s.id = b.scope_id
				JOIN governance_actor_roles r ON r.scope_id = b.scope_id
				CROSS JOIN LATERAL unnest(r.permissions) AS p(permission)
				CROSS JOIN LATERAL (SELECT COALESCE(r.created_by = ` + governanceScopeOwnerSQL("s") + `, false) AS owns_scope) author
				LEFT JOIN LATERAL ` + governanceGivenByOwnerSQL("s", "r.created_by", "'manage_roles'", "r.created_at") + ` may_grant ON NOT author.owns_scope
				LEFT JOIN LATERAL ` + governanceGivenByOwnerSQL("s", "r.created_by", "p.permission", "r.created_at") + ` given ON NOT author.owns_scope
				WHERE b.target_kind = t.target_kind
				  AND b.target_id = t.target_id
				  AND (author.owns_scope OR (p.permission <> 'manage_roles' AND may_grant.held AND given.held))
				  AND r.actor_type IN ('user', 'group', 'system')
				  AND ` + governanceGrantActiveSQL("r") + `
				  AND ` + governanceGrantActiveSQL("b") + `
				  AND ` + governanceScopeActiveSQL("s") + `
			),
			authority AS (
				SELECT g.actor_user_id AS user_id, g.permission,
				       GREATEST(g.granted_at, g.bound_at) AS since,
				       CASE WHEN bool_or(g.valid_until IS NULL) THEN NULL ELSE max(g.valid_until) END AS valid_until
				FROM grants g
				WHERE g.bound_by_owner
				  AND g.granted_by_owner
				  AND g.actor_type = 'user'
				  AND ` + governancePermissionScopePredicateSQL("g.permission", "g.permissions_scope") + `
				GROUP BY g.actor_user_id, g.permission, GREATEST(g.granted_at, g.bound_at)
			),
			held AS (
				SELECT author.bound_by, author.bound_at, a.permission,
				       CASE WHEN bool_or(a.valid_until IS NULL) THEN NULL ELSE max(a.valid_until) END AS valid_until
				FROM (SELECT DISTINCT g.bound_by, g.bound_at FROM grants g WHERE NOT g.bound_by_owner) author
				JOIN authority a ON a.user_id = author.bound_by
				 AND a.since <= author.bound_at
				GROUP BY author.bound_by, author.bound_at, a.permission
			),
			manager_grants AS (
				SELECT g.actor_type, g.actor_user_id, g.actor_ref, g.scope_id,
				       g.target_kind, g.target_id, g.permissions_scope, g.permission, g.valid_from,
				       LEAST(g.valid_until, may_bind.valid_until, holds.valid_until) AS valid_until
				FROM grants g
				JOIN held may_bind ON may_bind.bound_by = g.bound_by
				 AND may_bind.bound_at = g.bound_at
				 AND may_bind.permission = 'manage_roles'
				JOIN held holds ON holds.bound_by = g.bound_by
				 AND holds.bound_at = g.bound_at
				 AND holds.permission = g.permission
				WHERE NOT g.bound_by_owner
				  AND g.permission <> 'manage_roles'
			)
			SELECT actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id,
			       array_agg(permission ORDER BY permission) AS permissions, permissions_scope,
			       max(valid_from) AS valid_from, min(valid_until) AS valid_until
			FROM (
				SELECT ` + key + `, permission,
				       CASE WHEN bool_or(valid_from IS NULL) THEN NULL ELSE min(valid_from) END AS valid_from,
				       CASE WHEN bool_or(valid_until IS NULL) THEN NULL ELSE max(valid_until) END AS valid_until
				FROM (
					SELECT ` + key + `, permission, valid_from, valid_until FROM grants WHERE bound_by_owner
					UNION ALL
					SELECT ` + key + `, permission, valid_from, valid_until FROM manager_grants
				) granted
				GROUP BY ` + key + `, permission
			) by_permission
			GROUP BY ` + key + `
		) rights`
}

// ListGovernanceEffectiveTargets returns the objects on which the actor has
// permissions through a governance role, without those of deleted accounts.
func (db *DB) ListGovernanceEffectiveTargets(ctx context.Context, actor model.GovernanceActor, filter model.GovernanceEffectiveTargetFilter) ([]model.GovernanceActorTarget, error) {
	args := []any{strings.TrimSpace(actor.ActorType), actor.ActorUserID, actor.ActorRef}
	query := `
		SELECT actor_type, actor_user_id, actor_ref, scope_id, target_kind, target_id,
		       granted.permissions, permissions_scope, valid_from, valid_until
		FROM governance_actor_target_projection gatp
		CROSS JOIN LATERAL (
			SELECT array_agg(p.permission ORDER BY p.position) AS permissions
			FROM unnest(gatp.permissions) WITH ORDINALITY AS p(permission, position)
			WHERE ` + governanceGrantableSQL("p.permission") + `
		) granted
		WHERE granted.permissions IS NOT NULL
		  AND actor_type = $1
		  AND (
			($2::uuid IS NOT NULL AND actor_user_id = $2::uuid)
			OR ($2::uuid IS NULL AND actor_ref = $3)
		  )
		  AND ` + governanceValidNowSQL("gatp") + `
		  AND ` + targetKeptSQL("gatp.target_kind", "gatp.target_id")
	if strings.TrimSpace(filter.TargetKind) != "" {
		args = append(args, strings.TrimSpace(filter.TargetKind))
		query += fmt.Sprintf(" AND target_kind = $%d", len(args))
	}
	if strings.TrimSpace(filter.TargetID) != "" {
		args = append(args, strings.TrimSpace(filter.TargetID))
		query += fmt.Sprintf(" AND target_id = $%d", len(args))
	}
	if strings.TrimSpace(filter.Permission) != "" {
		permissionArg := len(args) + 1
		args = append(args, strings.TrimSpace(filter.Permission))
		query += fmt.Sprintf(" AND $%d = ANY(granted.permissions)", len(args))
		query += " AND " + governancePermissionScopePredicateSQL(fmt.Sprintf("$%d", permissionArg), "permissions_scope")
	}
	if strings.TrimSpace(filter.PermissionsScope) != "" {
		args = append(args, strings.TrimSpace(filter.PermissionsScope))
		query += fmt.Sprintf(" AND permissions_scope = $%d", len(args))
	}
	query += fmt.Sprintf(" ORDER BY target_kind, target_id LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, targetLimit(filter.Limit), targetOffset(filter.Offset))

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list governance effective targets: %w", err)
	}
	defer rows.Close()
	var out []model.GovernanceActorTarget
	for rows.Next() {
		var target model.GovernanceActorTarget
		if err := rows.Scan(
			&target.ActorType, &target.ActorUserID, &target.ActorRef, &target.ScopeID,
			&target.TargetKind, &target.TargetID, &target.Permissions,
			&target.PermissionsScope, &target.ValidFrom, &target.ValidUntil,
		); err != nil {
			return nil, err
		}
		out = append(out, target)
	}
	return out, rows.Err()
}

// governanceGrantableSQL reports whether a role gives its actor a permission
// on the object of the projection row gatp. Who sees a place or region of a
// user, and its shape, is up to that user alone, as with segments: both depend
// on the user's privacy zones.
func governanceGrantableSQL(permissionExpr string) string {
	owned := func(k targetObjectKind) string {
		return fmt.Sprintf(`EXISTS (
			SELECT 1 FROM %s o
			WHERE gatp.target_kind = '%s' AND o.id = gatp.target_id
			  AND o.lifecycle_owner_kind = 'user' AND o.owner_user_id IS DISTINCT FROM gatp.actor_user_id
		)`, k.table, k.kind)
	}
	return fmt.Sprintf(`NOT (%s IN ('publish', 'edit_geometry') AND (%s OR %s))`,
		permissionExpr, owned(targetPlaces), owned(targetRegions))
}

func governanceEffectivePermissionsSQL(targetKind, targetIDExpr, actorUserExpr string) string {
	return `COALESCE(ARRAY(
		SELECT DISTINCT permission.permission
		` + governanceGrantedPermissionsSQL(targetKindLiteral(targetKind), targetIDExpr, actorUserExpr) + `
		  AND ` + governanceGrantableSQL("permission.permission") + `
		ORDER BY permission.permission
		), '{}'::text[])`
}

func governanceEffectiveReportPermissionsSQL(targetKind, targetIDExpr, actorUserExpr string) string {
	return governanceReportPermissionsExprSQL(targetKindLiteral(targetKind), targetIDExpr, actorUserExpr)
}

func governanceReportPermissionsExprSQL(targetKindExpr, targetIDExpr, actorUserExpr string) string {
	return `COALESCE(ARRAY(
		SELECT DISTINCT permission.permission
		` + governanceGrantedPermissionsSQL(targetKindExpr, targetIDExpr, actorUserExpr) + `
		  AND permission.permission = 'manage_reports'
		ORDER BY permission.permission
	), '{}'::text[])`
}

func governanceTargetVisibleSQL(targetKindExpr, targetIDExpr, actorUserExpr string) string {
	return `EXISTS (
		SELECT 1
		` + governanceGrantedPermissionsSQL(targetKindExpr, targetIDExpr, actorUserExpr) + `
	)`
}

// governanceGrantedPermissionsSQL selects permissions covered by a current
// binding, with governanceGrantableSQL filtering them when listing rights.
func governanceGrantedPermissionsSQL(targetKindExpr, targetIDExpr, actorUserExpr string) string {
	return `FROM governance_actor_target_projection gatp
		CROSS JOIN LATERAL unnest(gatp.permissions) AS permission(permission)
		WHERE gatp.actor_type = 'user'
		  AND gatp.actor_user_id = ` + actorUserExpr + `
		  AND gatp.target_kind = ` + targetKindExpr + `
		  AND gatp.target_id = ` + targetIDExpr + `
		  AND ` + governanceValidNowSQL("gatp") + `
		  AND ` + governancePermissionScopePredicateSQL("permission.permission", "gatp.permissions_scope")
}

// governanceValidNowSQL holds inside the validity window of a scope, role,
// binding or derived row.
func governanceValidNowSQL(alias string) string {
	prefix := targetColumnPrefix(alias)
	return `(` + prefix + `valid_from IS NULL OR ` + prefix + `valid_from <= NOW())
		AND (` + prefix + `valid_until IS NULL OR ` + prefix + `valid_until > NOW())`
}

// governanceGrantActiveSQL holds while a role or a binding counts: it is not
// revoked and valid now.
func governanceGrantActiveSQL(alias string) string {
	return targetColumnPrefix(alias) + `revoked_at IS NULL AND ` + governanceValidNowSQL(alias)
}

// governanceScopeActiveSQL holds while a scope gives rights: it is not
// archived and valid now.
func governanceScopeActiveSQL(alias string) string {
	return targetColumnPrefix(alias) + `archived_at IS NULL AND ` + governanceValidNowSQL(alias)
}

// governanceScopeOwnerSQL is the account that owns the scope: its owner
// account, or for a scope without one the account that created it.
func governanceScopeOwnerSQL(scopeAlias string) string {
	prefix := targetColumnPrefix(scopeAlias)
	return `COALESCE(` + prefix + `owner_user_id, ` + prefix + `created_by)`
}

// governanceGivenByOwnerSQL selects whether the owner of the scope gave the
// user the permission, in roles that count now and are not younger than
// notAfterExpr, and until when (valid_until is NULL without an end).
//
// This is what a role holder may pass on in the scope. A role that somebody
// else gave them does not count for it, so nothing is passed on twice.
func governanceGivenByOwnerSQL(scopeAlias, userExpr, permissionExpr, notAfterExpr string) string {
	return `(
			SELECT count(*) > 0 AS held,
			       CASE WHEN bool_or(o.valid_until IS NULL) THEN NULL ELSE max(o.valid_until) END AS valid_until
			FROM governance_actor_roles o
			WHERE o.scope_id = ` + targetColumnPrefix(scopeAlias) + `id
			  AND o.actor_type = 'user'
			  AND o.actor_user_id = ` + userExpr + `
			  AND o.created_by = ` + governanceScopeOwnerSQL(scopeAlias) + `
			  AND ` + permissionExpr + ` = ANY(o.permissions)
			  AND o.created_at <= ` + notAfterExpr + `
			  AND ` + governanceGrantActiveSQL("o") + `
		)`
}

// governanceUserRoleSQL holds when the user has a role in the scope that
// counts now; with managing, one that may manage the scope.
//
// A role counts when the owner of the scope gave it, or when its author may
// manage roles there by a role from the owner that is older than it. Only a
// role from the owner lets its holder manage the scope.
func governanceUserRoleSQL(scopeAlias, userExpr string, managing bool) string {
	given := `
			  AND (
				r.created_by = ` + governanceScopeOwnerSQL(scopeAlias) + `
				OR (SELECT may_grant.held FROM ` + governanceGivenByOwnerSQL(scopeAlias, "r.created_by", "'manage_roles'", "r.created_at") + ` may_grant)
			  )`
	if managing {
		given = `
			  AND r.created_by = ` + governanceScopeOwnerSQL(scopeAlias) + `
			  AND 'manage_roles' = ANY(r.permissions)`
	}
	return `EXISTS (
			SELECT 1
			FROM governance_actor_roles r
			WHERE r.scope_id = ` + targetColumnPrefix(scopeAlias) + `id
			  AND r.actor_type = 'user'
			  AND r.actor_user_id = ` + userExpr + given + `
			  AND ` + governanceGrantActiveSQL("r") + `
		)`
}

func governancePermissionScopePredicateSQL(permissionExpr, scopeExpr string) string {
	return fmt.Sprintf(`(
		%s = 'full'
		OR (%s = 'edit_metadata' AND %s = 'metadata')
		OR (%s = 'link_external_refs' AND %s = 'metadata')
		OR (%s = 'edit_geometry' AND %s = 'geometry')
		OR (%s = 'manage_reports' AND %s = 'reports')
		OR (%s = 'manage_events' AND %s = 'events')
		OR (%s = 'manage_members' AND %s = 'membership')
		OR (%s IN ('hide_or_archive', 'disable_leaderboard', 'disable_gps_download', 'resolve_claims') AND %s = 'moderation')
	)`,
		scopeExpr,
		permissionExpr, scopeExpr,
		permissionExpr, scopeExpr,
		permissionExpr, scopeExpr,
		permissionExpr, scopeExpr,
		permissionExpr, scopeExpr,
		permissionExpr, scopeExpr,
		permissionExpr, scopeExpr,
	)
}

func targetKindLiteral(targetKind string) string {
	switch strings.TrimSpace(targetKind) {
	case "place":
		return "'place'"
	case "region":
		return "'region'"
	case "collection":
		return "'collection'"
	case "course":
		return "'course'"
	default:
		return "''"
	}
}

func (db *DB) requireGovernanceBindingTargetAuthority(ctx context.Context, userID, targetKind, targetID string) error {
	userID = strings.TrimSpace(userID)
	targetKind = strings.TrimSpace(targetKind)
	targetID = strings.TrimSpace(targetID)
	if userID == "" || targetKind == "" || targetID == "" {
		return fmt.Errorf("%w: user and target are required", ErrTargetValidation)
	}
	ok, err := db.userCanManageGovernanceBindingTarget(ctx, userID, targetKind, targetID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrTargetNotFound
	}
	return nil
}

// userCanManageGovernanceBindingTarget reports whether the user may bind the
// object to a scope: as its owner, or with the right to manage roles on a
// place, region or collection.
func (db *DB) userCanManageGovernanceBindingTarget(ctx context.Context, userID, targetKind, targetID string) (bool, error) {
	targetKind = strings.TrimSpace(targetKind)
	if !slices.Contains(governanceBindingTargetKinds, targetKind) {
		return false, fmt.Errorf("%w: unsupported target kind %q", ErrTargetValidation, targetKind)
	}
	owned, err := governanceTargetOwnedBy(ctx, db.Pool, userID, targetKind, targetID)
	if err != nil || owned {
		return owned, err
	}
	return db.CanEditTarget(ctx, userID, targetKind, targetID, "manage_roles")
}

// governanceTargetOwnedBy reports whether the user owns the object now
// (governanceTargetOwnerSQL).
func governanceTargetOwnedBy(ctx context.Context, q rowQuerier, userID, targetKind, targetID string) (bool, error) {
	var owned bool
	if err := q.QueryRow(ctx, `
		SELECT COALESCE(`+governanceTargetOwnerSQL("$1::text", "$2::uuid", true)+` = $3::uuid, false)
	`, targetKind, targetID, userID).Scan(&owned); err != nil {
		return false, err
	}
	return owned, nil
}

// governanceEndsLater reports whether a change moves the end of a validity
// period back. A change sets or moves an end and never removes one.
func governanceEndsLater(current, change *time.Time) bool {
	return change != nil && current != nil && change.After(*current)
}

// governanceStartsEarlier reports whether a change moves the start of a
// validity period forward in time.
func governanceStartsEarlier(current, change *time.Time) bool {
	return change != nil && current != nil && change.Before(*current)
}

// governanceBindingTargetKinds are the kinds of object a binding can name.
var governanceBindingTargetKinds = []string{"place", "region", "collection", "course", "route_publication", "privacy_zone", "tag_zone"}

// governanceTargetOwnerSQL is the account that owns an object of one of
// governanceBindingTargetKinds, or NULL without such an account. With
// current, an archived place, region or collection and a retired publication
// have no owner.
func governanceTargetOwnerSQL(kindExpr, idExpr string, current bool) string {
	archived, retired := "", ""
	if current {
		archived, retired = " AND o.archived_at IS NULL", " AND o.retired_at IS NULL"
	}
	return `CASE ` + kindExpr + `
		WHEN 'place' THEN (SELECT o.owner_user_id FROM target_places o WHERE o.id = ` + idExpr + archived + `)
		WHEN 'region' THEN (SELECT o.owner_user_id FROM target_regions o WHERE o.id = ` + idExpr + archived + `)
		WHEN 'collection' THEN (SELECT o.owner_user_id FROM target_collections o WHERE o.id = ` + idExpr + archived + `)
		WHEN 'course' THEN (SELECT o.created_by FROM segments o WHERE o.id = ` + idExpr + `)
		WHEN 'route_publication' THEN (SELECT o.actor_user_id FROM route_course_publications o WHERE o.id = ` + idExpr + retired + `)
		WHEN 'privacy_zone' THEN (SELECT o.user_id FROM user_privacy_zones o WHERE o.id = ` + idExpr + `)
		WHEN 'tag_zone' THEN (SELECT tag.user_id FROM tag_zones o JOIN tags tag ON tag.id = o.tag_id WHERE o.id = ` + idExpr + `)
	END`
}

// requireGovernanceScopeManager checks on q, a pool or a transaction, that the
// user manages the scope now. Its owner manages it at any time until it is
// archived, also outside its validity window and without a role of their own
// that counts. Anyone else needs such a role from the owner, inside the window.
func requireGovernanceScopeManager(ctx context.Context, q rowQuerier, userID, scopeID string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" || strings.TrimSpace(scopeID) == "" {
		return fmt.Errorf("%w: user and scope are required", ErrTargetValidation)
	}
	var canManage bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM governance_scopes s
			WHERE s.id = $1
			  AND s.archived_at IS NULL
			  AND `+noDeletedAccountSQL("s.owner_user_id")+`
			  AND (
				COALESCE(`+governanceScopeOwnerSQL("s")+` = $2::uuid, false)
				OR `+governanceValidNowSQL("s")+` AND `+governanceUserRoleSQL("s", "$2::uuid", true)+`
			  )
		)
	`, scopeID, userID).Scan(&canManage); err != nil {
		return err
	}
	if canManage {
		return nil
	}
	return ErrTargetNotFound
}

func writeTargetChangeEventTx(ctx context.Context, tx pgx.Tx, subjectType, subjectID string, targetKind, targetID, scopeID *string, actorUserID, action string, beforeSnapshot, afterSnapshot any) error {
	var eventID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO target_change_events (
			subject_type, subject_id, target_kind, target_id, governance_scope_id,
			actor_user_id, action
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id
	`, subjectType, subjectID, targetKind, targetID, scopeID, actorUserID, action).Scan(&eventID); err != nil {
		return fmt.Errorf("insert target change event: %w", err)
	}
	if beforeSnapshot != nil {
		snapshotID, err := writeTargetRevisionSnapshotTx(ctx, tx, eventID, "before", subjectType, subjectID, targetKind, targetID, scopeID, actorUserID, beforeSnapshot)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE target_change_events SET before_snapshot_id = $1 WHERE id = $2`, snapshotID, eventID); err != nil {
			return fmt.Errorf("link target before revision snapshot: %w", err)
		}
	}
	if afterSnapshot == nil {
		return nil
	}
	snapshotID, err := writeTargetRevisionSnapshotTx(ctx, tx, eventID, "after", subjectType, subjectID, targetKind, targetID, scopeID, actorUserID, afterSnapshot)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE target_change_events SET after_snapshot_id = $1 WHERE id = $2`, snapshotID, eventID); err != nil {
		return fmt.Errorf("link target after revision snapshot: %w", err)
	}
	return nil
}

func writeTargetRevisionSnapshotTx(ctx context.Context, tx pgx.Tx, eventID, role, subjectType, subjectID string, targetKind, targetID, scopeID *string, actorUserID string, snapshot any) (string, error) {
	raw, err := json.Marshal(targetAuditSnapshot(subjectType, subjectID, targetKind, targetID, scopeID, snapshot))
	if err != nil {
		return "", fmt.Errorf("marshal target revision snapshot: %w", err)
	}
	hash := targetSnapshotHash(raw)
	var snapshotID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO target_revision_snapshots (
			change_event_id, snapshot_role, subject_type, subject_id,
			target_kind, target_id, governance_scope_id, snapshot_hash,
			redaction_policy, snapshot, created_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'owner_private', $9, $10)
		RETURNING id
	`, eventID, role, subjectType, subjectID, targetKind, targetID, scopeID, hash, raw, actorUserID).Scan(&snapshotID); err != nil {
		return "", fmt.Errorf("insert target revision snapshot: %w", err)
	}
	return snapshotID, nil
}

func targetAuditSnapshot(subjectType, subjectID string, targetKind, targetID, scopeID *string, snapshot any) map[string]any {
	raw, _ := json.Marshal(snapshot)
	return map[string]any{
		"schema":        "target_audit_v1",
		"subject_type":  subjectType,
		"subject_id":    subjectID,
		"target_kind":   targetKind,
		"target_id":     targetID,
		"scope_id":      scopeID,
		"snapshot_hash": targetSnapshotHash(raw),
	}
}

func targetSnapshotHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func governanceScopeColumnsSQL(alias string) string {
	prefix := targetColumnPrefix(alias)
	return prefix + `id, ` + prefix + `kind, ` + prefix + `anchor_target_kind,
		` + prefix + `anchor_target_id, ` + prefix + `anchor_collection_id,
		` + prefix + `owner_scope, ` + prefix + `owner_user_id, ` + prefix + `owner_ref,
		` + prefix + `visibility, ` + prefix + `origin_key, ` + prefix + `metadata,
		` + prefix + `valid_from, ` + prefix + `valid_until, ` + prefix + `created_by,
		` + prefix + `created_at, ` + prefix + `archived_at`
}

func governanceActorRoleColumnsSQL(alias string) string {
	prefix := targetColumnPrefix(alias)
	return prefix + `id, ` + prefix + `scope_id, ` + prefix + `actor_type,
		` + prefix + `actor_user_id, ` + prefix + `actor_ref, ` + prefix + `role,
		` + prefix + `permissions, ` + prefix + `public_credit, ` + prefix + `valid_from,
		` + prefix + `valid_until, ` + prefix + `created_by, ` + prefix + `created_at,
		` + prefix + `revoked_at, ` + prefix + `metadata`
}

func governanceScopeTargetBindingColumnsSQL(alias string) string {
	prefix := targetColumnPrefix(alias)
	return prefix + `id, ` + prefix + `scope_id, ` + prefix + `target_kind,
		` + prefix + `target_id, ` + prefix + `target_version_id, ` + prefix + `binding_reason,
		` + prefix + `permissions_scope, ` + prefix + `source, ` + prefix + `valid_from,
		` + prefix + `valid_until, ` + prefix + `audit_event_id, ` + prefix + `created_by,
		` + prefix + `created_at, ` + prefix + `revoked_at, ` + prefix + `metadata`
}

func scanGovernanceScope(row pgx.Row) (*model.GovernanceScope, error) {
	var scope model.GovernanceScope
	if err := row.Scan(
		&scope.ID, &scope.Kind, &scope.AnchorTargetKind, &scope.AnchorTargetID,
		&scope.AnchorCollectionID, &scope.OwnerScope, &scope.OwnerUserID, &scope.OwnerRef,
		&scope.Visibility, &scope.OriginKey, &scope.Metadata, &scope.ValidFrom,
		&scope.ValidUntil, &scope.CreatedBy, &scope.CreatedAt, &scope.ArchivedAt,
	); err != nil {
		return nil, err
	}
	return &scope, nil
}

func scanGovernanceActorRole(row pgx.Row) (*model.GovernanceActorRole, error) {
	var role model.GovernanceActorRole
	if err := row.Scan(
		&role.ID, &role.ScopeID, &role.ActorType, &role.ActorUserID,
		&role.ActorRef, &role.Role, &role.Permissions, &role.PublicCredit,
		&role.ValidFrom, &role.ValidUntil, &role.CreatedBy, &role.CreatedAt,
		&role.RevokedAt, &role.Metadata,
	); err != nil {
		return nil, err
	}
	return &role, nil
}

func scanGovernanceScopeTargetBinding(row pgx.Row) (*model.GovernanceScopeTargetBinding, error) {
	var binding model.GovernanceScopeTargetBinding
	if err := row.Scan(
		&binding.ID, &binding.ScopeID, &binding.TargetKind, &binding.TargetID,
		&binding.TargetVersionID, &binding.BindingReason, &binding.PermissionsScope,
		&binding.Source, &binding.ValidFrom, &binding.ValidUntil, &binding.AuditEventID,
		&binding.CreatedBy, &binding.CreatedAt, &binding.RevokedAt, &binding.Metadata,
	); err != nil {
		return nil, err
	}
	return &binding, nil
}
