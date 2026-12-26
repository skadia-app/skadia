package migrations_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The read-only role reads the recording time of a request receipt and its
// key, of the own account only. Every other column stays closed to it.
func TestMigration_WorkshopReceiptTimesReader_RoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	users := []string{recordingsViewUser(t, tx), recordingsViewUser(t, tx)}
	receipts := []string{uuid.NewString(), uuid.NewString()}
	for i, user := range users {
		recordingsViewExec(t, tx, `INSERT INTO workshop_requests(user_id,id,operation_count) VALUES($1,$2,1)`, user, receipts[i])
	}
	// asReader runs query as the read-only role for one account and returns
	// the receipts it yields, or the error.
	asReader := func(user, query string) ([]string, error) {
		t.Helper()
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer sp.Rollback(ctx)
		if _, err := sp.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true), set_config('role', public.skadia_db_role('skadia_readonly'), true)`, user); err != nil {
			t.Fatal(err)
		}
		rows, err := sp.Query(ctx, query)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	const times = `SELECT id::text FROM workshop_requests WHERE recorded_at IS NOT NULL ORDER BY id`

	for _, direction := range []string{"down", "up", "down", "up"} {
		if _, err = tx.Exec(ctx, readMigrationSQL(t, "*_workshop_receipt_times_reader."+direction+".sql")); err != nil {
			t.Fatalf("%s: %v", direction, err)
		}
		rows, err := tx.Query(ctx, `SELECT a.attname::text FROM pg_attribute a, public.skadia_db_role('skadia_readonly') r
 WHERE a.attrelid='public.workshop_requests'::regclass AND a.attnum>0 AND NOT a.attisdropped
   AND has_column_privilege(r,a.attrelid,a.attnum,'SELECT') ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		want := []string{}
		if direction == "up" {
			want = []string{"id", "recorded_at", "user_id"}
		}
		if !slices.Equal(readable, want) {
			t.Fatalf("%s: the read-only role reads the columns %v, want %v", direction, readable, want)
		}
		var more bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege(r,'workshop_requests','SELECT,INSERT,UPDATE,DELETE')
 OR has_any_column_privilege(r,'workshop_requests','INSERT,UPDATE,REFERENCES')
 OR has_any_column_privilege(public.skadia_db_role('skadia_sql_agent'),'workshop_requests','SELECT')
 FROM public.skadia_db_role('skadia_readonly') r`).Scan(&more); err != nil || more {
			t.Fatalf("%s: further privileges on workshop_requests: %v, err=%v", direction, more, err)
		}

		// Account A, B, A.
		for _, i := range []int{0, 1, 0} {
			got, err := asReader(users[i], times)
			if direction == "down" {
				if err == nil {
					t.Fatalf("down: account %d reads receipts without the grant: %v", i, got)
				}
				continue
			}
			if err != nil || !slices.Equal(got, []string{receipts[i]}) {
				t.Fatalf("up: account %d reads %v (err %v), want only its receipt %s", i, got, err, receipts[i])
			}
		}
		if direction == "down" {
			continue
		}
		if got, err := asReader("", times); err != nil || len(got) != 0 {
			t.Fatalf("up: without an account the role reads %v (err %v), want nothing", got, err)
		}
		for _, private := range []string{"operation_count", "body_hash", "digest", "result"} {
			if got, err := asReader(users[0], `SELECT `+private+`::text FROM workshop_requests`); err == nil {
				t.Fatalf("up: the read-only role reads %s: %v", private, got)
			}
		}
		if got, err := asReader(users[0], `SELECT id::text FROM workshop_requests WHERE true FOR UPDATE`); err == nil {
			t.Fatalf("up: the read-only role locks receipts: %v", got)
		}
	}
}

// Without the account rule as the schema created it, or with a further rule
// that lets the read-only role read rows, the grant would open more than the
// own receipts. The migration stops with a hint and changes nothing.
func TestMigration_WorkshopReceiptTimesReader_NeedsTheAccountRule(t *testing.T) {
	ctx := t.Context()
	const condition = `user_id = nullif(current_setting('app.current_user_id', true), '')::uuid`
	furtherRuleFor := func(role string) string {
		return `DO $$ BEGIN EXECUTE format('CREATE POLICY further ON workshop_requests FOR SELECT TO %I USING (true)',
 public.skadia_db_role('` + role + `')); END $$`
	}
	for name, tc := range map[string]struct {
		prepare, message, hint string
	}{
		"row-level security off": {prepare: `ALTER TABLE workshop_requests DISABLE ROW LEVEL SECURITY`, message: "no row-level security"},
		"no account rule":        {prepare: `DROP POLICY workshop_owner ON workshop_requests`, message: "no row-level security"},
		"rule for one role":      {prepare: `ALTER POLICY workshop_owner ON workshop_requests TO CURRENT_USER`, message: "no row-level security"},
		"rule for one command": {prepare: `DROP POLICY workshop_owner ON workshop_requests;
 CREATE POLICY workshop_owner ON workshop_requests FOR SELECT USING (` + condition + `)`, message: "no row-level security"},
		"rule with another condition": {prepare: `ALTER POLICY workshop_owner ON workshop_requests USING (true)`, message: "another condition"},
		"rule without a reading condition": {prepare: `DROP POLICY workshop_owner ON workshop_requests;
 CREATE POLICY workshop_owner ON workshop_requests WITH CHECK (` + condition + `)`, message: "another condition"},
		"further rule for all roles": {prepare: `CREATE POLICY further ON workshop_requests USING (true)`,
			message: "further permissive policy further, which applies to PUBLIC", hint: "PUBLIC"},
		"further rule for the read-only role": {prepare: furtherRuleFor("skadia_readonly"),
			message: "further permissive policy further, which applies to the read-only role"},
		"further rule for a role of the read-only role": {prepare: furtherRuleFor("skadia_sql_agent"),
			message: "further permissive policy further, which applies to the read-only role"},
		"no read-only role": {prepare: `DO $$ BEGIN EXECUTE format('ALTER ROLE %I RENAME TO %I',
 public.skadia_db_role('skadia_readonly'), 'renamed_' || public.skadia_db_role('skadia_readonly')); END $$`, message: "does not exist"},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := migrationTestPool(t).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			for _, sql := range []string{readMigrationSQL(t, "*_workshop_receipt_times_reader.down.sql"), tc.prepare, `SAVEPOINT before_up`} {
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			_, err = tx.Exec(ctx, readMigrationSQL(t, "*_workshop_receipt_times_reader.up.sql"))
			var refused *pgconn.PgError
			if !errors.As(err, &refused) {
				t.Fatalf("the migration was not refused: %v", err)
			}
			if !strings.Contains(refused.Message, tc.message) {
				t.Errorf("message %q does not contain %q", refused.Message, tc.message)
			}
			if !strings.HasSuffix(refused.Hint, "nothing was changed.") || !strings.Contains(refused.Hint, tc.hint) {
				t.Errorf("hint %q, want one that names %q and ends on \"nothing was changed.\"", refused.Hint, tc.hint)
			}
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_up`); err != nil {
				t.Fatal(err)
			}
			var granted bool
			if err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(has_any_column_privilege(oid,'workshop_requests','SELECT')), false)
 FROM pg_roles WHERE rolname LIKE '%' || public.skadia_db_role('skadia_readonly')`).Scan(&granted); err != nil || granted {
				t.Fatalf("grant after the refused migration: %v, err=%v", granted, err)
			}
		})
	}
}

// Rules that cannot widen what the read-only role reads do not stop the
// migration: a restricting rule, a rule for writing, a rule for another role.
func TestMigration_WorkshopReceiptTimesReader_KeepsUnrelatedRules(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, sql := range []string{
		readMigrationSQL(t, "*_workshop_receipt_times_reader.down.sql"),
		`CREATE ROLE "Other.Reader"`,
		`CREATE POLICY narrower ON workshop_requests AS RESTRICTIVE USING (true)`,
		`CREATE POLICY writer ON workshop_requests FOR INSERT WITH CHECK (true)`,
		`CREATE POLICY elsewhere ON workshop_requests FOR SELECT TO "Other.Reader" USING (true)`,
		readMigrationSQL(t, "*_workshop_receipt_times_reader.up.sql"),
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%.60s: %v", sql, err)
		}
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM pg_policy WHERE polrelid='public.workshop_requests'::regclass`).Scan(&left); err != nil || left != 4 {
		t.Fatalf("policies after the migration: %d, want the account rule and the three of this test; err=%v", left, err)
	}
}

// A database user whose name has capitals and a dot owns the table and runs
// the migration: up, down, up. Each account still reads only its receipt.
func TestMigration_WorkshopReceiptTimesReader_MixedCaseDatabaseUser(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	users := []string{recordingsViewUser(t, tx), recordingsViewUser(t, tx)}
	receipts := []string{uuid.NewString(), uuid.NewString()}
	for i, user := range users {
		recordingsViewExec(t, tx, `INSERT INTO workshop_requests(user_id,id,operation_count) VALUES($1,$2,1)`, user, receipts[i])
	}
	const owner = `"Skadia.Owner"`
	for _, sql := range []string{
		readMigrationSQL(t, "*_workshop_receipt_times_reader.down.sql"),
		`CREATE ROLE ` + owner,
		`ALTER TABLE workshop_requests OWNER TO ` + owner,
		`GRANT EXECUTE ON FUNCTION public.skadia_db_role(text, text) TO ` + owner,
		`SET LOCAL ROLE ` + owner,
	} {
		recordingsViewExec(t, tx, sql)
	}
	for _, direction := range []string{"up", "down", "up"} {
		var runner string
		if err := tx.QueryRow(ctx, `SELECT current_user::text`).Scan(&runner); err != nil || runner != "Skadia.Owner" {
			t.Fatalf("%s runs as %q, err=%v", direction, runner, err)
		}
		if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_workshop_receipt_times_reader."+direction+".sql")); err != nil {
			t.Fatalf("%s: %v", direction, err)
		}
	}
	recordingsViewExec(t, tx, `RESET ROLE`)
	for _, i := range []int{0, 1, 0} {
		recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true), set_config('role', public.skadia_db_role('skadia_readonly'), true)`, users[i])
		rows, err := tx.Query(ctx, `SELECT id::text FROM workshop_requests WHERE recorded_at IS NOT NULL`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, []string{receipts[i]}) {
			t.Fatalf("account %d reads %v (err %v), want only its receipt %s", i, got, err, receipts[i])
		}
		recordingsViewExec(t, tx, `RESET ROLE`)
	}
}
