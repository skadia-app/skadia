package migrate

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// protectedTag reports the refusal the guard of system tags raises itself.
func protectedTag(err error) bool {
	pg, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pg.Code == "P0001" && strings.HasPrefix(pg.Message, "System-Tags")
}

// tagsLeft counts the tags of an account by kind.
func tagsLeft(t *testing.T, tx pgx.Tx, account string) (plain, system int) {
	t.Helper()
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE NOT is_system), count(*) FILTER (WHERE is_system)
        FROM tags WHERE user_id=$1`, account).Scan(&plain, &system); err != nil {
		t.Fatal(err)
	}
	return plain, system
}

// Each role that may delete tags removes its own plain tags, one statement
// after the other on one connection, and is refused a system tag. A refusal
// undoes what its transaction deleted before. Tags of another account stay.
func TestMigration_SystemTagDeleteGuard_Delete(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	const plainTags = 14
	execRuleSQL(t, tx, `INSERT INTO tags (user_id,name) SELECT u, 'plain '||n FROM unnest($1::uuid[]) u, generate_series(1,$2::int) n`, []string{owner, other}, 2*plainTags)
	execRuleSQL(t, tx, `INSERT INTO tags (user_id,name,is_system) SELECT u, 'system', true FROM unnest($1::uuid[]) u`, []string{owner, other})
	for i, role := range []string{"skadia_account", "skadia_tool_rw"} {
		if err := as(role, owner, func(sp pgx.Tx) error {
			for n := range plainTags {
				name := fmt.Sprintf("plain %d", i*plainTags+n+1)
				deleted, err := sp.Exec(ctx, `DELETE FROM tags WHERE name=$1`, name)
				if err != nil || deleted.RowsAffected() != 1 {
					return fmt.Errorf("%s: deleted %d rows: %w", name, deleted.RowsAffected(), err)
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		if plain, system := tagsLeft(t, tx, owner); plain != (1-i)*plainTags || system != 1 {
			t.Fatalf("%s: %d plain and %d system tags left", role, plain, system)
		}
		// The plain tag deleted first comes back with the refused system tag.
		execRuleSQL(t, tx, `INSERT INTO tags (user_id,name) VALUES ($1,'undone')`, owner)
		if err := as(role, owner, func(sp pgx.Tx) error {
			if _, err := sp.Exec(ctx, `DELETE FROM tags WHERE name='undone'`); err != nil {
				return fmt.Errorf("plain tag: %w", err)
			}
			_, err := sp.Exec(ctx, `DELETE FROM tags WHERE is_system`)
			return err
		}); !protectedTag(err) {
			t.Fatalf("%s deleted a system tag or failed differently: %v", role, err)
		}
		if plain, system := tagsLeft(t, tx, owner); plain != (1-i)*plainTags+1 || system != 1 {
			t.Fatalf("%s: %d plain and %d system tags left after the refusal", role, plain, system)
		}
		execRuleSQL(t, tx, `DELETE FROM tags WHERE user_id=$1 AND name='undone'`, owner)
	}
	if plain, system := tagsLeft(t, tx, other); plain != 2*plainTags || system != 1 {
		t.Fatalf("other account: %d plain and %d system tags left", plain, system)
	}
}

// The system tags of an account go with the account when it finishes its
// own deletion.
func TestMigration_SystemTagDeleteGuard_AccountDeletion(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	execRuleSQL(t, tx, `INSERT INTO tags (user_id,name,is_system) SELECT u, 'system', true FROM unnest($1::uuid[]) u`, []string{owner, other})
	execRuleSQL(t, tx, `DELETE FROM activities WHERE user_id=$1`, owner)
	execRuleSQL(t, tx, `UPDATE users SET is_active=false, deleted_at=now(), purge_started_at=now() WHERE id=$1`, owner)
	if err := as("skadia_account", owner, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `SELECT public.skadia_finish_account_deletion()`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if plain, system := tagsLeft(t, tx, owner); plain != 0 || system != 0 {
		t.Fatalf("deleted account kept %d plain and %d system tags", plain, system)
	}
	if _, system := tagsLeft(t, tx, other); system != 1 {
		t.Fatalf("other account has %d system tags", system)
	}
}
