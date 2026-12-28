// Package accesssql builds visibility predicates for queries and database rules.
package accesssql

import (
	"fmt"
	"strings"
)

// AccountNotDeletedSQL holds unless the account is marked as deleted. Its data
// stays until the account is removed for good, so that it can be restored. A
// query that shows it to others uses this condition to leave it out until then.
// userID is a column or parameter that is not null. The deleted accounts are
// read once per query, not per row.
func AccountNotDeletedSQL(userID string) string {
	return userID + ` NOT IN (SELECT id FROM public.skadia_accounts WHERE deleted_at IS NOT NULL)`
}

// NoDeletedAccountSQL is AccountNotDeletedSQL for a column that may be null,
// because the content belongs to an organization or its author is gone.
func NoDeletedAccountSQL(userID string) string {
	return "(" + userID + " IS NULL OR " + AccountNotDeletedSQL(userID) + ")"
}

// SegmentKeptSQL holds unless the segment goes with a deleted account.
// Imported lifts stay: they belong to whoever imported them first only
// technically.
func SegmentKeptSQL(segments string) string {
	return "(" + ImportedLiftSQL(segments) + " OR " + AccountNotDeletedSQL(segments+".created_by") + ")"
}

// KeptForViewerSQL applies one of the conditions above unless the viewer also
// sees what deleted accounts shared, as administrators do.
func KeptForViewerSQL(seesDeletedExpr, keptSQL string) string {
	if seesDeletedExpr == "false" {
		return keptSQL
	}
	return "(" + seesDeletedExpr + " = true OR " + keptSQL + ")"
}

// ViewGrantSQL holds if the user has a grant to view the access scope and its
// owner is not deleted, or the user sees what deleted accounts shared. Scopes
// opened by a link are resolved beforehand (ResolveVisibleAccessScopes).
func ViewGrantSQL(scopeExpr, userExpr, seesDeletedExpr string) string {
	return fmt.Sprintf(`EXISTS (
		SELECT 1
		FROM object_access_scopes oas
		WHERE oas.id = %s
		  AND %s
	)`, scopeExpr, OpenAccessScopeSQL("oas",
		KeptForViewerSQL(seesDeletedExpr, NoDeletedAccountSQL("oas.owner_user_id")), UserPrincipalSQL(userExpr)))
}

// OpenAccessScopeSQL is the rule for a share that is in force, for the queries
// of the application: the access scope behind alias is not revoked and has a
// view grant that is not revoked. ownerKeptSQL adds what must hold for the
// owner of the scope; readers pass the rule for deleted accounts, checks
// limited to the owner's own scopes pass nothing. principalSQL narrows the
// grant as in ActiveViewGrantSQL. Who owns the scope is for the caller to say.
//
// The restricted database roles get the same conditions from the view
// skadia_view_grants (migration share_view_grants). A change of the rule
// belongs in both.
func OpenAccessScopeSQL(alias, ownerKeptSQL, principalSQL string) string {
	sql := alias + ".revoked_at IS NULL"
	if ownerKeptSQL != "" {
		sql += " AND " + ownerKeptSQL
	}
	return sql + " AND " + ActiveViewGrantSQL(alias+".id", principalSQL)
}

// ActiveViewGrantSQL holds if the access scope has a view grant that is not
// revoked. principalSQL, if not empty, limits it to the grants of the
// principals it names; it refers to the grant as oag.
func ActiveViewGrantSQL(scopeExpr, principalSQL string) string {
	if principalSQL != "" {
		principalSQL = " AND (" + principalSQL + ")"
	}
	return fmt.Sprintf(`EXISTS (
		SELECT 1
		FROM object_access_grants oag
		WHERE oag.access_scope_id = %s
		  AND oag.permission = 'view'
		  AND oag.revoked_at IS NULL%s
	)`, scopeExpr, principalSQL)
}

// UserPrincipalSQL names the grants given to one account, for
// ActiveViewGrantSQL.
func UserPrincipalSQL(userExpr string) string {
	return fmt.Sprintf("(oag.principal_kind = 'user' AND oag.principal_user_id = %s)", userExpr)
}

// ReadableSegmentSQL decides who may read a segment and lists the courses and
// route publications in collections: visible access as above, or a governance
// permission on the course. userExpr must have type uuid.
func ReadableSegmentSQL(alias, userExpr, adminExpr, seesDeletedExpr, resolvedScopesExpr string) string {
	return SegmentAccessSQL(alias, userExpr, adminExpr, KeptForViewerSQL(seesDeletedExpr, SegmentKeptSQL(alias)),
		SharedSegmentSQL(alias, SegmentGrantSQL(alias, userExpr, seesDeletedExpr, resolvedScopesExpr)),
		GovernanceTargetVisibleSQL("'course'", alias+".id", userExpr))
}

// SegmentAccessSQL is the one rule for who sees a segment: its owner, an
// administrator, everyone if it is public, and those for whom one of the
// grants holds. The last two need keptExpr: the segment does not go with a
// deleted account.
func SegmentAccessSQL(alias, userExpr, adminExpr, keptExpr string, grants ...string) string {
	return fmt.Sprintf(`(
		%[1]s.created_by = %[2]s
		OR %[3]s = true
		OR ((%[1]s.visibility = 'public' OR %[5]s) AND %[4]s)
	)`, alias, userExpr, adminExpr, keptExpr, strings.Join(grants, " OR "))
}

func SharedSegmentSQL(alias, grantExpr string) string {
	return fmt.Sprintf("(%s.visibility = 'shared' AND (%s))", alias, grantExpr)
}

func SegmentGrantSQL(alias, userExpr, seesDeletedExpr, resolvedScopesExpr string) string {
	grant := ViewGrantSQL(alias+".access_scope_id", userExpr, seesDeletedExpr)
	if strings.TrimSpace(resolvedScopesExpr) != "" {
		grant += fmt.Sprintf(" OR %s.access_scope_id = ANY(%s)", alias, resolvedScopesExpr)
	}
	return grant
}

// ImportedLiftSQL matches lifts imported from map data; segments is the name or
// alias of the table. Only the lift detection stores and replaces their
// efforts. Lifts a user drew have no osm_lift_id and are matched like every
// other segment.
func ImportedLiftSQL(segments string) string {
	return "(" + segments + ".segment_type = 'lift' AND " + segments + ".osm_lift_id IS NOT NULL)"
}

// A contribution can use its author's scope or a grant to the author
// from the owner of the subject. Neither changes access to the subject.
func OverlayScopeSQL(scope, author, owner string) string {
	return `EXISTS (
        SELECT FROM object_access_scopes s
        WHERE s.id = ` + scope + `
          AND s.owner_kind = 'user'
          AND (s.owner_user_id = ` + author + ` OR (
              s.owner_user_id = ` + owner + ` AND ` + ActiveViewGrantSQL("s.id", UserPrincipalSQL(author)) + `))
          AND ` + OpenAccessScopeSQL("s", NoDeletedAccountSQL("s.owner_user_id"), "") + `
    )`
}

func OverlayAccessSQL(alias, userColumn, userRef, scopeRef, kept string) string {
	return fmt.Sprintf(`(
        %[1]s.%[4]s = %[2]s
		OR ((
			%[1]s.visibility = 'public'
			OR (%[1]s.visibility = 'shared' AND %[1]s.access_scope_id = ANY(%[3]s))
		) AND %[5]s)
	)`, alias, userRef, scopeRef, userColumn, kept)
}

// TargetAccessSQL is the one rule for who sees a place, region or collection:
// its owner, an administrator, everyone if it is public, and those with a
// share or a governance permission. What belongs to a deleted account is left
// to the first two and to those for whom seesDeletedExpr holds.
func TargetAccessSQL(alias, kindExpr, idExpr, userExpr, adminExpr, seesDeletedExpr, scopesExpr string) string {
	return fmt.Sprintf(`(
		%[1]s.owner_user_id = %[2]s
		OR %[3]s = true
		OR ((
			%[1]s.visibility = 'public'
			OR (%[1]s.visibility = 'shared' AND %[1]s.access_scope_id = ANY(%[4]s))
			OR %[5]s
		) AND %[6]s)
	)`, alias, userExpr, adminExpr, scopesExpr, GovernanceTargetVisibleSQL(kindExpr, idExpr, userExpr),
		KeptForViewerSQL(seesDeletedExpr, NoDeletedAccountSQL(alias+".owner_user_id")))
}

func TargetColumnPrefix(alias string) string {
	if strings.TrimSpace(alias) == "" {
		return ""
	}
	return strings.TrimSpace(alias) + "."
}
