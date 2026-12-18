package database

import "testing"

func TestVisibleSegmentAccessSQLPreservesGrantAlternatives(t *testing.T) {
	const prefix = `(
		seg.visibility = 'public'
		OR seg.created_by = $1::uuid
		OR $2::boolean = true
		OR (
			seg.visibility = 'shared'
			AND (EXISTS (
		SELECT 1
		FROM object_access_scopes oas
		JOIN object_access_grants oag ON oag.access_scope_id = oas.id
		WHERE oas.id = seg.access_scope_id
		  AND oas.revoked_at IS NULL
		  AND oag.revoked_at IS NULL
		  AND oag.permission = 'view'
		  AND oag.principal_kind = 'user'
		  AND oag.principal_user_id = $1::uuid
	)`
	const suffix = `)
		)
	)`
	for _, tc := range []struct {
		name, scopes, extra string
	}{
		{name: "account grant"},
		{name: "blank resolved scopes", scopes: "  "},
		{name: "resolved scopes", scopes: "$3::uuid[]", extra: " OR seg.access_scope_id = ANY($3::uuid[])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := visibleSegmentAccessWithScopesSQL("seg", "$1::uuid", "$2::boolean", tc.scopes)
			want := prefix + tc.extra + suffix
			if got != want {
				t.Fatalf("visibility SQL = %s\nwant %s", got, want)
			}
		})
	}
	if got, want := visibleSegmentAccessSQL("seg", "$1::uuid", "$2::boolean"), prefix+suffix; got != want {
		t.Fatalf("account visibility SQL = %s\nwant %s", got, want)
	}
}

func TestVisibleSegmentAccessForCurrentUserSQL(t *testing.T) {
	got := VisibleSegmentAccessForCurrentUserSQL("candidate")
	const want = `(
		candidate.visibility = 'public'
		OR candidate.created_by = NULLIF(current_setting('app.current_user_id', true), '')::uuid
		OR false = true
		OR (
			candidate.visibility = 'shared'
			AND (public.skadia_current_user_can_view_access_scope(candidate.access_scope_id))
		)
	)`
	if got != want {
		t.Fatalf("current-account visibility SQL = %s\nwant %s", got, want)
	}
}
