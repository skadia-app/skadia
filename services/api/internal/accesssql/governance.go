package accesssql

import (
	"fmt"
	"strings"
)

const (
	PlaceKind   = "place"
	PlaceTable  = "target_places"
	RegionKind  = "region"
	RegionTable = "target_regions"
)

// GovernanceGrantableSQL reports whether a role gives its actor a permission
// on the object of the projection row gatp. Who sees a place or region of a
// user, and its shape, is up to that user alone, as with segments: both depend
// on the user's privacy zones.
func GovernanceGrantableSQL(permissionExpr string) string {
	owned := func(table, kind string) string {
		return fmt.Sprintf(`EXISTS (
			SELECT 1 FROM %s o
			WHERE gatp.target_kind = '%s' AND o.id = gatp.target_id
			  AND o.lifecycle_owner_kind = 'user' AND o.owner_user_id IS DISTINCT FROM gatp.actor_user_id
		)`, table, kind)
	}
	return fmt.Sprintf(`NOT (%s IN ('publish', 'edit_geometry') AND (%s OR %s))`,
		permissionExpr, owned(PlaceTable, PlaceKind), owned(RegionTable, RegionKind))
}

func GovernanceEffectivePermissionsSQL(targetKind, targetIDExpr, actorUserExpr string) string {
	return `COALESCE(ARRAY(
		SELECT DISTINCT permission.permission
		` + governanceGrantedPermissionsSQL(TargetKindLiteral(targetKind), targetIDExpr, actorUserExpr) + `
		  AND ` + GovernanceGrantableSQL("permission.permission") + `
		ORDER BY permission.permission
		), '{}'::text[])`
}

// GovernancePermissionSQL tests one permission using the same effective rights
// as object updates and generated shared-object rules.
func GovernancePermissionSQL(targetKind, targetIDExpr, actorUserExpr, permissionExpr string) string {
	return permissionExpr + " = ANY(" + GovernanceEffectivePermissionsSQL(targetKind, targetIDExpr, actorUserExpr) + ")"
}

func GovernanceReportPermissionsExprSQL(targetKindExpr, targetIDExpr, actorUserExpr string) string {
	return `COALESCE(ARRAY(
		SELECT DISTINCT permission.permission
		` + governanceGrantedPermissionsSQL(targetKindExpr, targetIDExpr, actorUserExpr) + `
		  AND permission.permission = 'manage_reports'
		ORDER BY permission.permission
	), '{}'::text[])`
}

func GovernanceTargetVisibleSQL(targetKindExpr, targetIDExpr, actorUserExpr string) string {
	return `EXISTS (
		SELECT 1
		` + governanceGrantedPermissionsSQL(targetKindExpr, targetIDExpr, actorUserExpr) + `
	)`
}

// governanceGrantedPermissionsSQL selects permissions covered by a current
// binding, with GovernanceGrantableSQL filtering them when listing rights.
func governanceGrantedPermissionsSQL(targetKindExpr, targetIDExpr, actorUserExpr string) string {
	return `FROM governance_actor_target_projection gatp
		CROSS JOIN LATERAL unnest(gatp.permissions) AS permission(permission)
		WHERE gatp.actor_type = 'user'
		  AND gatp.actor_user_id = ` + actorUserExpr + `
		  AND gatp.target_kind = ` + targetKindExpr + `
		  AND gatp.target_id = ` + targetIDExpr + `
		  AND ` + GovernanceValidNowSQL("gatp") + `
		  AND ` + GovernancePermissionScopePredicateSQL("permission.permission", "gatp.permissions_scope")
}

// GovernanceValidNowSQL holds inside the validity window of a scope, role,
// binding or derived row.
func GovernanceValidNowSQL(alias string) string {
	prefix := TargetColumnPrefix(alias)
	return `(` + prefix + `valid_from IS NULL OR ` + prefix + `valid_from <= NOW())
		AND (` + prefix + `valid_until IS NULL OR ` + prefix + `valid_until > NOW())`
}

// GovernanceGrantActiveSQL holds while a role or a binding counts: it is not
// revoked and valid now.
func GovernanceGrantActiveSQL(alias string) string {
	return TargetColumnPrefix(alias) + `revoked_at IS NULL AND ` + GovernanceValidNowSQL(alias)
}

// GovernanceScopeActiveSQL holds while a scope gives rights: it is not
// archived and valid now.
func GovernanceScopeActiveSQL(alias string) string {
	return TargetColumnPrefix(alias) + `archived_at IS NULL AND ` + GovernanceValidNowSQL(alias)
}

// GovernanceScopeOwnerSQL is the account that owns the scope: its owner
// account, or for a scope without one the account that created it.
func GovernanceScopeOwnerSQL(scopeAlias string) string {
	prefix := TargetColumnPrefix(scopeAlias)
	return `COALESCE(` + prefix + `owner_user_id, ` + prefix + `created_by)`
}

// GovernanceGivenByOwnerSQL selects whether the owner of the scope gave the
// user the permission, in roles that count now and are not younger than
// notAfterExpr, and until when (valid_until is NULL without an end).
//
// This is what a role holder may pass on in the scope. A role that somebody
// else gave them does not count for it, so nothing is passed on twice.
func GovernanceGivenByOwnerSQL(scopeAlias, userExpr, permissionExpr, notAfterExpr string) string {
	return `(
			SELECT count(*) > 0 AS held,
			       CASE WHEN bool_or(o.valid_until IS NULL) THEN NULL ELSE max(o.valid_until) END AS valid_until
			FROM governance_actor_roles o
			WHERE o.scope_id = ` + TargetColumnPrefix(scopeAlias) + `id
			  AND o.actor_type = 'user'
			  AND o.actor_user_id = ` + userExpr + `
			  AND o.created_by = ` + GovernanceScopeOwnerSQL(scopeAlias) + `
			  AND ` + permissionExpr + ` = ANY(o.permissions)
			  AND o.created_at <= ` + notAfterExpr + `
			  AND ` + GovernanceGrantActiveSQL("o") + `
		)`
}

// GovernanceUserRoleSQL holds when the user has a role in the scope that
// counts now; with managing, one that may manage the scope.
//
// A role counts when the owner of the scope gave it, or when its author may
// manage roles there by a role from the owner that is older than it. Only a
// role from the owner lets its holder manage the scope.
func GovernanceUserRoleSQL(scopeAlias, userExpr string, managing bool) string {
	given := `
			  AND (
				r.created_by = ` + GovernanceScopeOwnerSQL(scopeAlias) + `
				OR (SELECT may_grant.held FROM ` + GovernanceGivenByOwnerSQL(scopeAlias, "r.created_by", "'manage_roles'", "r.created_at") + ` may_grant)
			  )`
	if managing {
		given = `
			  AND r.created_by = ` + GovernanceScopeOwnerSQL(scopeAlias) + `
			  AND 'manage_roles' = ANY(r.permissions)`
	}
	return `EXISTS (
			SELECT 1
			FROM governance_actor_roles r
			WHERE r.scope_id = ` + TargetColumnPrefix(scopeAlias) + `id
			  AND r.actor_type = 'user'
			  AND r.actor_user_id = ` + userExpr + given + `
			  AND ` + GovernanceGrantActiveSQL("r") + `
		)`
}

func GovernancePermissionScopePredicateSQL(permissionExpr, scopeExpr string) string {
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

func TargetKindLiteral(targetKind string) string {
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

// GovernanceTargetOwnerSQL is the account that owns an object of one of
// governanceBindingTargetKinds, or NULL without such an account. With
// current, an archived place, region or collection and a retired publication
// have no owner.
func GovernanceTargetOwnerSQL(kindExpr, idExpr string, current bool) string {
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
