package database

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
)

// The account's own grants always count. Scopes opened by a link are added to
// them, never put in their place.
func TestVisibleSegmentAccessSQLKeepsAccountGrants(t *testing.T) {
	accountGrant := accesssql.ViewGrantSQL("seg.access_scope_id", "$1::uuid", "$2::boolean")
	const linkGrant = "seg.access_scope_id = ANY("
	for _, tc := range []struct {
		name, scopes string
		link         bool
	}{
		{name: "account grant"},
		{name: "blank resolved scopes", scopes: "  "},
		{name: "resolved scopes", scopes: "$3::uuid[]", link: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for rule, got := range map[string]string{
				"visible":  visibleSegmentAccessWithScopesSQL("seg", "$1::uuid", "$2::boolean", "$2::boolean", tc.scopes),
				"readable": accesssql.ReadableSegmentSQL("seg", "$1::uuid", "$2::boolean", "$2::boolean", tc.scopes),
			} {
				if !strings.Contains(got, accountGrant) {
					t.Errorf("%s: the account's grants are missing: %s", rule, got)
				}
				if strings.Contains(got, linkGrant) != tc.link {
					t.Errorf("%s: link scopes = %t, want %t: %s", rule, !tc.link, tc.link, got)
				}
			}
		})
	}
	if got, want := visibleSegmentAccessSQL("seg", "$1::uuid", "$2::boolean"),
		visibleSegmentAccessWithScopesSQL("seg", "$1::uuid", "$2::boolean", "$2::boolean", ""); got != want {
		t.Fatalf("account visibility SQL = %s\nwant %s", got, want)
	}
}

// The restricted reader has no rights on the access-control tables, so the
// rule for it goes through the database functions.
func TestVisibleSegmentAccessForCurrentUserSQL(t *testing.T) {
	got := VisibleSegmentAccessForCurrentUserSQL("candidate")
	if !strings.Contains(got, "public.skadia_current_user_can_view_access_scope(candidate.access_scope_id)") {
		t.Fatalf("the grant helper is missing: %s", got)
	}
	for _, table := range []string{"object_access_", "governance_", "users"} {
		if strings.Contains(got, table) {
			t.Fatalf("reads %s directly: %s", table, got)
		}
	}
}
