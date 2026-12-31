package migrate

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The older row rules of three tables compare the row with the account of
// the session. A session without an account finds no row and writes none,
// where it may read or write at all. A session with an account still reaches
// only its own rows, on the side that reads and on the side that writes.
func TestMigration_GuestRowRules_EmptyAccount(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	inserts := map[string]string{
		"agent_audit_log":  `INSERT INTO agent_audit_log (user_id,session_id,tool_call_id,tool_name,args,result_status) VALUES ($1,gen_random_uuid(),'call','tool','{}','executed')`,
		"automation_rules": `INSERT INTO automation_rules (user_id,name,conditions,actions) VALUES ($1,'rule '||gen_random_uuid(),'[]','[]')`,
		"chat_write_trust": `INSERT INTO chat_write_trust (user_id,identity_hash,model_label,level) VALUES ($1,md5(random()::text)||md5(random()::text),'model','auto_single')`,
	}
	for table, insert := range inserts {
		execRuleSQL(t, tx, insert, owner)
		execRuleSQL(t, tx, insert, other)
		for _, role := range []string{"skadia_account", "skadia_tool_ro", "skadia_tool_rw"} {
			var reads bool
			if err := tx.QueryRow(ctx, `SELECT has_table_privilege(skadia_db_role($1), $2, 'SELECT')`, role, table).Scan(&reads); err != nil {
				t.Fatal(err)
			}
			if !reads {
				continue
			}
			for account, want := range map[string]int{"": 0, owner: 1} {
				var seen int
				if err := as(role, account, func(sp pgx.Tx) error {
					return sp.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&seen)
				}); err != nil || seen != want {
					t.Errorf("%s as %s with account %q: %d rows, want %d: %v", table, role, account, seen, want, err)
				}
			}
		}
		for account, target := range map[string]string{"": owner, owner: other} {
			if err := as("skadia_account", account, func(sp pgx.Tx) error {
				_, err := sp.Exec(ctx, insert, target)
				return err
			}); !refused(err) {
				t.Errorf("%s: account %q added a row of %s: %v", table, account, target, err)
			}
			// The assistant removes automation rules as well.
			removers := []string{"skadia_account"}
			if table == "automation_rules" {
				removers = append(removers, "skadia_tool_rw")
			}
			for _, role := range removers {
				var removed int64
				if err := as(role, account, func(sp pgx.Tx) error {
					gone, err := sp.Exec(ctx, `DELETE FROM `+table+` WHERE user_id=$1`, target)
					removed = gone.RowsAffected()
					return err
				}); err != nil || removed != 0 {
					t.Errorf("%s: %s with account %q removed %d rows of %s: %v", table, role, account, removed, target, err)
				}
			}
		}
		if err := as("skadia_account", owner, func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, insert, owner)
			return err
		}); err != nil {
			t.Errorf("%s: own row: %v", table, err)
		}
	}
}

// A role that only the older rules govern still takes the account off its
// own audit entries, and off no others. Without an account it changes none.
// The statement names no row: reading the changed entries is not part of
// what the purge rule allows.
func TestMigration_GuestRowRules_AuditAnonymization(t *testing.T) {
	tx, owner, other, _ := boundTx(t)
	ctx := t.Context()
	role := "skadia_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	execRuleSQL(t, tx, `CREATE ROLE `+role+` NOLOGIN`)
	execRuleSQL(t, tx, `GRANT UPDATE ON agent_audit_log TO `+role)
	execRuleSQL(t, tx, `INSERT INTO agent_audit_log (user_id,session_id,tool_call_id,tool_name,args,result_status)
        SELECT id,gen_random_uuid(),'call','tool','{}','executed' FROM unnest($1::uuid[]) id`, []string{owner, other})
	anonymize := func(account string) (changed int64, err error) {
		err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			if _, err := sp.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true)`, account); err != nil {
				return err
			}
			if _, err := sp.Exec(ctx, `SET LOCAL ROLE `+role); err != nil {
				return err
			}
			done, err := sp.Exec(ctx, `UPDATE agent_audit_log SET user_id=NULL`)
			if err != nil {
				return err
			}
			changed = done.RowsAffected()
			_, err = sp.Exec(ctx, `RESET ROLE`)
			return err
		})
		return changed, err
	}
	if changed, err := anonymize(""); err != nil || changed != 0 {
		t.Fatalf("without an account: %d entries changed: %v", changed, err)
	}
	if changed, err := anonymize(owner); err != nil || changed != 1 {
		t.Fatalf("own entries: %d changed: %v", changed, err)
	}
	var left []string
	if err := tx.QueryRow(ctx, `SELECT ARRAY(SELECT user_id::text FROM agent_audit_log WHERE user_id=ANY($1::uuid[]))`, []string{owner, other}).Scan(&left); err != nil || len(left) != 1 || left[0] != other {
		t.Fatalf("entries that still name an account: %v, %v", left, err)
	}
}
