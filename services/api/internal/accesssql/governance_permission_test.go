package accesssql

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGovernancePermissionUsesEffectiveRights(t *testing.T) {
	for _, kind := range []string{"place", "region", "collection"} {
		t.Run(kind, func(t *testing.T) {
			want := "$3::text = ANY(" + GovernanceEffectivePermissionsSQL(kind, "$1::uuid", "$2::uuid") + ")"
			if got := GovernancePermissionSQL(kind, "$1::uuid", "$2::uuid", "$3::text"); got != want {
				t.Fatalf("permission predicate = %s, want %s", got, want)
			}
		})
	}
}

func TestSharedObjectOpeningUsesEffectiveRights(t *testing.T) {
	data, err := SharedAccountRules()
	if err != nil {
		t.Fatal(err)
	}
	var rules map[string]struct {
		Open string `json:"open"`
	}
	if err := json.Unmarshal(data, &rules); err != nil {
		t.Fatal(err)
	}
	const viewer = "(SELECT NULLIF(current_setting('app.current_user_id', true), '')::uuid)"
	for _, kind := range []string{"place", "region", "collection"} {
		t.Run(kind, func(t *testing.T) {
			opening := rules["target_"+kind+"s"].Open
			permission := strings.Join(strings.Fields(GovernancePermissionSQL(kind, "t.id", viewer, "'publish'")), " ")
			if !strings.Contains(opening, permission) {
				t.Fatalf("opening rule does not use the effective publish permission")
			}
		})
	}
}
