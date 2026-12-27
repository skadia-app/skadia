package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrObjectAccessValidation = errors.New("object access validation failed")
	ErrObjectAccessNotFound   = errors.New("object access scope not found")
)

func (db *DB) CreateObjectAccessScope(ctx context.Context, input model.ObjectAccessScopeInput) (*model.ObjectAccessScope, error) {
	if strings.TrimSpace(input.OwnerUserID) == "" {
		return nil, fmt.Errorf("%w: owner user is required", ErrObjectAccessValidation)
	}
	scopeKind := strings.TrimSpace(input.ScopeKind)
	if scopeKind == "" {
		scopeKind = "manual"
	}
	createdBy := strings.TrimSpace(input.CreatedBy)
	if createdBy == "" {
		createdBy = input.OwnerUserID
	}
	if len(input.Grants) == 0 {
		return nil, fmt.Errorf("%w: at least one view grant is required", ErrObjectAccessValidation)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create object access scope: %w", err)
	}
	defer tx.Rollback(ctx)

	var label *string
	if trimmed := strings.TrimSpace(input.Label); trimmed != "" {
		label = &trimmed
	}

	scope := &model.ObjectAccessScope{}
	if err := tx.QueryRow(ctx, `
		INSERT INTO object_access_scopes (
			owner_kind, owner_user_id, scope_kind, label, created_by
		)
		VALUES ('user', $1, $2, $3, $4)
		RETURNING id, owner_kind, owner_user_id, owner_ref, scope_kind, label, created_by, created_at, revoked_at, metadata
	`, input.OwnerUserID, scopeKind, label, createdBy).Scan(
		&scope.ID, &scope.OwnerKind, &scope.OwnerUserID, &scope.OwnerRef,
		&scope.ScopeKind, &scope.Label, &scope.CreatedBy,
		&scope.CreatedAt, &scope.RevokedAt, &scope.Metadata,
	); err != nil {
		return nil, fmt.Errorf("insert object access scope: %w", err)
	}

	for _, grantInput := range input.Grants {
		grant, err := insertObjectAccessGrant(ctx, tx, scope.ID, grantInput)
		if err != nil {
			return nil, err
		}
		scope.Grants = append(scope.Grants, *grant)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create object access scope: %w", err)
	}
	return scope, nil
}

func (db *DB) ListObjectAccessScopes(ctx context.Context, ownerUserID string) ([]model.ObjectAccessScope, error) {
	if strings.TrimSpace(ownerUserID) == "" {
		return nil, fmt.Errorf("%w: owner user is required", ErrObjectAccessValidation)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT id, owner_kind, owner_user_id, owner_ref, scope_kind, label,
		       created_by, created_at, revoked_at, metadata
		FROM object_access_scopes
		WHERE owner_kind = 'user'
		  AND owner_user_id = $1
		ORDER BY created_at DESC, id DESC
	`, ownerUserID)
	if err != nil {
		return nil, fmt.Errorf("list object access scopes: %w", err)
	}
	defer rows.Close()

	scopes := []model.ObjectAccessScope{}
	scopeIndex := map[string]int{}
	for rows.Next() {
		var scope model.ObjectAccessScope
		if err := rows.Scan(
			&scope.ID, &scope.OwnerKind, &scope.OwnerUserID, &scope.OwnerRef,
			&scope.ScopeKind, &scope.Label, &scope.CreatedBy,
			&scope.CreatedAt, &scope.RevokedAt, &scope.Metadata,
		); err != nil {
			return nil, err
		}
		scopeIndex[scope.ID] = len(scopes)
		scopes = append(scopes, scope)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(scopes) == 0 {
		return scopes, nil
	}

	ids := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		ids = append(ids, scope.ID)
	}
	grantRows, err := db.Pool.Query(ctx, `
		SELECT id, access_scope_id, principal_kind, principal_user_id, principal_ref,
		       principal_selector, principal_selector_hash, link_token_hash,
		       permission, created_at, revoked_at
		FROM object_access_grants
		WHERE access_scope_id = ANY($1::uuid[])
		ORDER BY created_at ASC, id ASC
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("list object access grants: %w", err)
	}
	defer grantRows.Close()

	for grantRows.Next() {
		var grant model.ObjectAccessGrant
		if err := grantRows.Scan(
			&grant.ID, &grant.AccessScopeID, &grant.PrincipalKind,
			&grant.PrincipalUserID, &grant.PrincipalRef,
			&grant.PrincipalSelector, &grant.PrincipalSelectorHash,
			&grant.LinkTokenHash, &grant.Permission,
			&grant.CreatedAt, &grant.RevokedAt,
		); err != nil {
			return nil, err
		}
		if idx, ok := scopeIndex[grant.AccessScopeID]; ok {
			scopes[idx].Grants = append(scopes[idx].Grants, grant)
		}
	}
	if err := grantRows.Err(); err != nil {
		return nil, err
	}
	return scopes, nil
}

func (db *DB) RevokeObjectAccessScope(ctx context.Context, scopeID, ownerUserID string) error {
	if strings.TrimSpace(scopeID) == "" || strings.TrimSpace(ownerUserID) == "" {
		return fmt.Errorf("%w: scope and owner are required", ErrObjectAccessValidation)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin revoke object access scope: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE object_access_scopes
		SET revoked_at = COALESCE(revoked_at, NOW())
		WHERE id = $1
		  AND owner_kind = 'user'
		  AND owner_user_id = $2
	`, scopeID, ownerUserID)
	if err != nil {
		return fmt.Errorf("revoke object access scope: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrObjectAccessNotFound
	}
	if err := db.demoteSharedObjectsForScopeTx(ctx, tx, scopeID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit revoke object access scope: %w", err)
	}
	return nil
}

func (db *DB) RevokeObjectAccessGrants(ctx context.Context, scopeID, ownerUserID string, grantIDs []string) error {
	if strings.TrimSpace(scopeID) == "" || strings.TrimSpace(ownerUserID) == "" {
		return fmt.Errorf("%w: scope and owner are required", ErrObjectAccessValidation)
	}
	if len(grantIDs) == 0 {
		return nil
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin revoke object access grants: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE object_access_grants g
		SET revoked_at = COALESCE(g.revoked_at, NOW())
		FROM object_access_scopes s
		WHERE g.access_scope_id = s.id
		  AND g.access_scope_id = $1
		  AND s.owner_kind = 'user'
		  AND s.owner_user_id = $2
		  AND g.id = ANY($3::uuid[])
	`, scopeID, ownerUserID, grantIDs)
	if err != nil {
		return fmt.Errorf("revoke object access grants: %w", err)
	}
	if tag.RowsAffected() != int64(len(grantIDs)) {
		return ErrObjectAccessNotFound
	}
	var hasLiveGrant bool
	if err := tx.QueryRow(ctx, `SELECT `+accesssql.ActiveViewGrantSQL("$1", ""), scopeID).Scan(&hasLiveGrant); err != nil {
		return fmt.Errorf("check live object access grants: %w", err)
	}
	if !hasLiveGrant {
		if err := db.demoteSharedObjectsForScopeTx(ctx, tx, scopeID); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit revoke object access grants: %w", err)
	}
	return nil
}

func (db *DB) demoteSharedObjectsForScopeTx(ctx context.Context, tx pgx.Tx, scopeID string) error {
	rows, err := tx.Query(ctx, `
		SELECT id::text
		FROM segments
		WHERE visibility = 'shared'
		  AND access_scope_id = $1
		ORDER BY id
		FOR UPDATE
	`, scopeID)
	if err != nil {
		return fmt.Errorf("load shared segments of revoked scope: %w", err)
	}
	segmentIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("load shared segments of revoked scope: %w", err)
	}
	if err := setSegmentAccessTx(ctx, tx, segmentIDs, "private", nil); err != nil {
		return err
	}
	if _, _, err := makeTargetObjectsPrivateTx(ctx, tx, `visibility = 'shared' AND access_scope_id = $1`, scopeID); err != nil {
		return err
	}
	collectionIDs, err := returnedIDsTx(ctx, tx, `
		UPDATE target_collections
		SET visibility = 'private', access_scope_id = NULL, updated_at = NOW()
		WHERE visibility = 'shared' AND access_scope_id = $1
		RETURNING id`, scopeID)
	if err != nil {
		return fmt.Errorf("demote shared target collections for revoked scope: %w", err)
	}
	if err := rebuildTargetCollectionSummariesTx(ctx, tx, `id = ANY($1)`, collectionIDs); err != nil {
		return err
	}
	return nil
}

func insertObjectAccessGrant(ctx context.Context, q Querier, scopeID string, input model.ObjectAccessGrantInput) (*model.ObjectAccessGrant, error) {
	kind := strings.TrimSpace(input.PrincipalKind)
	if kind == "" {
		return nil, fmt.Errorf("%w: principal kind is required", ErrObjectAccessValidation)
	}
	permission := strings.TrimSpace(input.Permission)
	if permission == "" {
		permission = "view"
	}
	if permission != "view" {
		return nil, fmt.Errorf("%w: object access grants are view-only", ErrObjectAccessValidation)
	}
	if err := validateObjectAccessGrantShape(kind, input); err != nil {
		return nil, err
	}

	selectorRaw, selectorHash, err := canonicalObjectAccessSelector(input.PrincipalSelector)
	if err != nil {
		return nil, err
	}
	if kind == "link_token" {
		if input.LinkTokenHash == nil || !strings.HasPrefix(*input.LinkTokenHash, "sha256:") {
			return nil, fmt.Errorf("%w: link_token grants require a token hash", ErrObjectAccessValidation)
		}
	}

	grant := &model.ObjectAccessGrant{}
	if err := q.QueryRow(ctx, `
		INSERT INTO object_access_grants (
			access_scope_id, principal_kind, principal_user_id, principal_ref,
			principal_selector, principal_selector_hash, link_token_hash, permission
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, access_scope_id, principal_kind, principal_user_id, principal_ref,
		          principal_selector, principal_selector_hash, link_token_hash,
		          permission, created_at, revoked_at
	`, scopeID, kind, input.PrincipalUserID, input.PrincipalRef, selectorRaw, selectorHash, input.LinkTokenHash, permission).Scan(
		&grant.ID, &grant.AccessScopeID, &grant.PrincipalKind,
		&grant.PrincipalUserID, &grant.PrincipalRef,
		&grant.PrincipalSelector, &grant.PrincipalSelectorHash,
		&grant.LinkTokenHash, &grant.Permission, &grant.CreatedAt, &grant.RevokedAt,
	); err != nil {
		return nil, fmt.Errorf("insert object access grant: %w", err)
	}
	return grant, nil
}

func validateObjectAccessGrantShape(kind string, input model.ObjectAccessGrantInput) error {
	switch kind {
	case "user":
		if input.PrincipalUserID == nil || strings.TrimSpace(*input.PrincipalUserID) == "" ||
			input.PrincipalRef != nil || input.LinkTokenHash != nil {
			return fmt.Errorf("%w: user grants require only principal_user_id", ErrObjectAccessValidation)
		}
	case "link_token":
		if input.LinkTokenHash == nil || strings.TrimSpace(*input.LinkTokenHash) == "" ||
			input.PrincipalUserID != nil || input.PrincipalRef != nil {
			return fmt.Errorf("%w: link_token grants require only link_token_hash", ErrObjectAccessValidation)
		}
	default:
		return fmt.Errorf("%w: unsupported principal kind %q", ErrObjectAccessValidation, kind)
	}
	return nil
}

func canonicalObjectAccessSelector(selector map[string]any) ([]byte, string, error) {
	if selector == nil {
		selector = map[string]any{}
	}
	raw, err := json.Marshal(selector)
	if err != nil {
		return nil, "", fmt.Errorf("%w: marshal principal selector: %v", ErrObjectAccessValidation, err)
	}
	if string(raw) == "{}" {
		return raw, "", nil
	}
	sum := sha256.Sum256(raw)
	return raw, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (db *DB) ValidateObjectAccessScopeForShare(ctx context.Context, scopeID, ownerUserID string) error {
	return validateObjectAccessScopeForShare(ctx, db.Pool, scopeID, ownerUserID)
}

func validateObjectAccessScopeForShare(ctx context.Context, q rowQuerier, scopeID, ownerUserID string) error {
	var exists bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM object_access_scopes s
			WHERE s.id = $1
			  AND s.owner_kind = 'user'
			  AND s.owner_user_id = $2
			  AND `+accesssql.OpenAccessScopeSQL("s", "", "")+`
		)
	`, scopeID, ownerUserID).Scan(&exists); err != nil {
		return fmt.Errorf("validate object access scope: %w", err)
	}
	if !exists {
		return ErrObjectAccessNotFound
	}
	return nil
}

// ResolveVisibleAccessScopes returns the scopes that the account, the link or
// the principals may view. Those of a deleted account are left out unless the
// viewer sees what deleted accounts shared.
func (db *DB) ResolveVisibleAccessScopes(ctx context.Context, viewerUserID string, seesDeleted bool, linkTokenHash *string, dynamicRefs []model.ObjectAccessPrincipalRef) ([]string, error) {
	args := []any{seesDeleted}
	clauses := []string{}

	if strings.TrimSpace(viewerUserID) != "" {
		args = append(args, viewerUserID)
		clauses = append(clauses, accesssql.UserPrincipalSQL(fmt.Sprintf("$%d::uuid", len(args))))
	}
	if linkTokenHash != nil && strings.TrimSpace(*linkTokenHash) != "" {
		args = append(args, *linkTokenHash)
		clauses = append(clauses, fmt.Sprintf("(oag.principal_kind = 'link_token' AND oag.link_token_hash = $%d)", len(args)))
	}
	for _, ref := range dynamicRefs {
		if ref.PrincipalKind == "" || ref.PrincipalRef == "" {
			continue
		}
		args = append(args, ref.PrincipalKind, ref.PrincipalRef, ref.PrincipalSelectorHash)
		clauses = append(clauses, fmt.Sprintf("(oag.principal_kind = $%d AND oag.principal_ref = $%d AND oag.principal_selector_hash = $%d)", len(args)-2, len(args)-1, len(args)))
	}
	if len(clauses) == 0 {
		return nil, nil
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT s.id
		FROM object_access_scopes s
		WHERE `+accesssql.OpenAccessScopeSQL("s", accesssql.KeptForViewerSQL("$1::boolean", accesssql.NoDeletedAccountSQL("s.owner_user_id")), strings.Join(clauses, " OR "))+`
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("resolve visible access scopes: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func visibleSegmentAccessSQL(alias, userExpr, adminExpr string) string {
	return visibleSegmentAccessWithScopesSQL(alias, userExpr, adminExpr, adminExpr, "")
}

// visibleSegmentAccessWithScopesSQL decides who sees a segment. adminExpr lifts
// every limit, seesDeletedExpr only the one for deleted accounts.
func visibleSegmentAccessWithScopesSQL(alias, userExpr, adminExpr, seesDeletedExpr, resolvedScopesExpr string) string {
	return accesssql.SegmentAccessSQL(alias, userExpr, adminExpr, accesssql.KeptForViewerSQL(seesDeletedExpr, accesssql.SegmentKeptSQL(alias)),
		accesssql.SharedSegmentSQL(alias, accesssql.SegmentGrantSQL(alias, userExpr, seesDeletedExpr, resolvedScopesExpr)))
}

// matchableSegmentSQL decides which segments a user's activities are matched
// against. Unlike the rules for what is shown, it keeps those of a deleted
// account: matching anew would otherwise retire the efforts of others there,
// and they would be missing once the account is restored.
func matchableSegmentSQL(alias, userExpr string) string {
	return visibleSegmentAccessWithScopesSQL(alias, userExpr, "false", "true", "")
}

// VisibleSegmentAccessForCurrentUserSQL applies segment visibility for a
// transaction-bound account without an administrative override or link scopes.
// The caller must set app.current_user_id transaction-locally before querying.
// The existing bounded helpers work with the restricted reader as well as the
// application pool, without direct reads of the access-control tables or users.
// alias must be a trusted SQL identifier, never user input.
func VisibleSegmentAccessForCurrentUserSQL(alias string) string {
	return accesssql.SegmentAccessSQL(
		alias,
		"NULLIF(current_setting('app.current_user_id', true), '')::uuid",
		"false",
		fmt.Sprintf("(%s OR %s.created_by IN (SELECT public.skadia_accounts_with_visible_segments()))", ImportedLiftSQL(alias), alias),
		accesssql.SharedSegmentSQL(alias, fmt.Sprintf("public.skadia_current_user_can_view_access_scope(%s.access_scope_id)", alias)),
	)
}

func validateSegmentAccessScopePair(visibility string, accessScopeID *string) error {
	switch visibility {
	case "", "public", "private":
		if accessScopeID != nil {
			return fmt.Errorf("%w: access_scope_id is only valid for shared segments", ErrSegmentValidation)
		}
	case "shared":
		if accessScopeID == nil || strings.TrimSpace(*accessScopeID) == "" {
			return fmt.Errorf("%w: shared segments require access_scope_id", ErrSegmentValidation)
		}
	default:
		return fmt.Errorf("%w: invalid segment visibility %q", ErrSegmentValidation, visibility)
	}
	return nil
}

func (db *DB) validateSegmentAccessScopeForOwner(ctx context.Context, visibility string, accessScopeID *string, ownerUserID string) error {
	return validateSegmentAccessScopeForOwner(ctx, db.Pool, visibility, accessScopeID, ownerUserID)
}

func validateSegmentAccessScopeForOwner(ctx context.Context, q rowQuerier, visibility string, accessScopeID *string, ownerUserID string) error {
	if err := validateSegmentAccessScopePair(visibility, accessScopeID); err != nil {
		return err
	}
	if visibility == "shared" {
		if err := validateObjectAccessScopeForShare(ctx, q, *accessScopeID, ownerUserID); err != nil {
			return fmt.Errorf("%w: %v", ErrSegmentValidation, err)
		}
	}
	return nil
}
