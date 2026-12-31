package migrate

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// tagNames reads the tag names an activity carries, in their order.
func tagNames(t *testing.T, tx pgx.Tx, activity string) (names []string) {
	t.Helper()
	if err := tx.QueryRow(t.Context(), `SELECT tags FROM activities WHERE id=$1`, activity).Scan(&names); err != nil {
		t.Fatal(err)
	}
	return names
}

// A renamed system tag takes its new name into the activities that carry
// it, for each role that may rename a tag. The statement names the tag of
// another account as well and leaves it and its activities alone.
func TestMigration_TagFunctionSettings_Rename(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	both := []string{owner, other}
	execRuleSQL(t, tx, `INSERT INTO tags (id,user_id,name,is_system) SELECT id,id,'Before',true FROM unnest($1::uuid[]) id`, both)
	execRuleSQL(t, tx, `UPDATE activities SET tags='{Before,Kept}' WHERE id=ANY($1::uuid[])`, both)
	for _, role := range []string{"skadia_account", "skadia_tool_rw"} {
		name, during := "After "+role, "unread"
		if err := as(role, owner, func(sp pgx.Tx) error {
			// The program locks the activities of the account itself before it renames.
			if _, err := sp.Exec(ctx, `SET LOCAL skadia.tag_rename_user_locked='true'`); err != nil {
				return err
			}
			changed, err := sp.Exec(ctx, `UPDATE tags SET name=$1 WHERE id=ANY($2::uuid[])`, name, both)
			if err != nil {
				return err
			}
			if changed.RowsAffected() != 1 {
				return fmt.Errorf("renamed %d tags", changed.RowsAffected())
			}
			return sp.QueryRow(ctx, `SELECT coalesce(current_setting('skadia.tag_rename_in_progress',true),'')`).Scan(&during)
		}); err != nil || during != "" {
			t.Fatalf("%s: rename left the setting at %q: %v", role, during, err)
		}
		if got := tagNames(t, tx, owner); !slices.Equal(got, []string{name, "Kept"}) {
			t.Fatalf("%s: activity of the account carries %v", role, got)
		}
		if got := tagNames(t, tx, other); !slices.Equal(got, []string{"Before", "Kept"}) {
			t.Fatalf("%s: activity of the other account carries %v", role, got)
		}
	}
}

// An account restores the tag memberships of its own imported activities.
// Called for another account, the function finds nothing to work on.
func TestMigration_TagFunctionSettings_LegacyMemberships(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	both := []string{owner, other}
	execRuleSQL(t, tx, `INSERT INTO tags (id,user_id,name) SELECT id,id,'Named' FROM unnest($1::uuid[]) id`, both)
	execRuleSQL(t, tx, `SET LOCAL skadia.skip_system_modifier_tag_sync='true'`)
	execRuleSQL(t, tx, `UPDATE activities SET tags='{" named "}' WHERE id=ANY($1::uuid[])`, both)
	execRuleSQL(t, tx, `RESET skadia.skip_system_modifier_tag_sync`)
	links := func() (accounts []string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT activity_id::text FROM activity_tags WHERE activity_id=ANY($1::uuid[]) ORDER BY 1)`, both).Scan(&accounts); err != nil {
			t.Fatal(err)
		}
		return accounts
	}
	for _, target := range []string{other, owner} {
		var during string
		if err := as("skadia_account", owner, func(sp pgx.Tx) error {
			if _, err := sp.Exec(ctx, `SELECT skadia_materialize_legacy_tag_memberships($1, NULL)`, target); err != nil {
				return err
			}
			return sp.QueryRow(ctx, `SELECT concat(current_setting('skadia.tag_rename_in_progress',true),
                current_setting('skadia.skip_system_modifier_tag_sync',true))`).Scan(&during)
		}); err != nil || during != "" {
			t.Fatalf("memberships of %s left the settings at %q: %v", target, during, err)
		}
		want := []string{}
		if target == owner {
			want = []string{owner}
		}
		if got := links(); !slices.Equal(got, want) {
			t.Fatalf("after the call for %s, linked activities are %v, want %v", target, got, want)
		}
	}
	if got := tagNames(t, tx, owner); !slices.Equal(got, []string{"Named"}) {
		t.Fatalf("activity of the account carries %v", got)
	}
	if got := tagNames(t, tx, other); !slices.Equal(got, []string{" named "}) {
		t.Fatalf("activity of the other account carries %v", got)
	}
}
