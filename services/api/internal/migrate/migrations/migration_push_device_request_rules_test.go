package migrations_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// pushDeviceRulesState describes everything the migration may touch, by name,
// so a snapshot compares across a rollback that recreates roles.
const pushDeviceRulesState = `
	SELECT jsonb_build_object(
		'rls', (SELECT jsonb_build_array(relrowsecurity, relforcerowsecurity, pg_get_userbyid(relowner))
			FROM pg_class WHERE oid = 'public.device_tokens'::regclass),
		'table_acl', (SELECT jsonb_agg(jsonb_build_array(pg_get_userbyid(a.grantor), a.grantee::regrole::text,
				a.privilege_type, a.is_grantable) ORDER BY 2, 3)
			FROM pg_class AS c CROSS JOIN LATERAL aclexplode(c.relacl) AS a
			WHERE c.oid = 'public.device_tokens'::regclass),
		'column_acl', (SELECT jsonb_agg(jsonb_build_array(att.attname, pg_get_userbyid(a.grantor),
				a.grantee::regrole::text, a.privilege_type, a.is_grantable) ORDER BY 1, 3, 4)
			FROM pg_attribute AS att CROSS JOIN LATERAL aclexplode(att.attacl) AS a
			WHERE att.attrelid = 'public.device_tokens'::regclass AND att.attnum > 0),
		'policies', (SELECT jsonb_agg(jsonb_build_array(p.polname, p.polcmd::text, p.polpermissive,
				(SELECT array_agg(r::regrole::text ORDER BY 1) FROM unnest(p.polroles) AS r),
				pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid),
				obj_description(p.oid, 'pg_policy')) ORDER BY p.polname)
			FROM pg_policy AS p WHERE p.polrelid = 'public.device_tokens'::regclass),
		'note', (SELECT jsonb_agg(to_jsonb(s)) FROM public.skadia_previous_request_rls AS s
			WHERE relation_name = 'device_tokens'),
		'role', (SELECT jsonb_build_array(rolcanlogin, rolinherit, rolsuper, rolcreatedb, rolcreaterole,
				rolreplication, rolbypassrls, shobj_description(oid, 'pg_authid'),
				(SELECT count(*) FROM pg_auth_members WHERE member = r.oid OR roleid = r.oid))
			FROM pg_roles AS r WHERE rolname = public.skadia_db_role('skadia_push')),
		'function', (SELECT jsonb_build_array(pg_get_userbyid(proowner), prosecdef, proconfig, md5(prosrc),
				(SELECT jsonb_agg(jsonb_build_array(pg_get_userbyid(a.grantor), a.grantee::regrole::text,
					a.privilege_type, a.is_grantable) ORDER BY 2) FROM aclexplode(proacl) AS a))
			FROM pg_proc WHERE oid = to_regprocedure('public.skadia_register_push_device(text,text,text)')),
		'schema_acl', (SELECT jsonb_agg(jsonb_build_array(a.grantee::regrole::text, a.privilege_type) ORDER BY 1, 2)
			FROM pg_namespace AS n CROSS JOIN LATERAL aclexplode(n.nspacl) AS a
			WHERE n.nspname = 'public' AND a.grantee = (SELECT oid FROM pg_roles
				WHERE rolname = public.skadia_db_role('skadia_push')))
	)::text`

// pushDeviceRulesAbsent is true when nothing of the migration is installed.
const pushDeviceRulesAbsent = `
	SELECT NOT (SELECT relrowsecurity OR relforcerowsecurity FROM pg_class WHERE oid = 'public.device_tokens'::regclass)
		AND NOT EXISTS (SELECT FROM pg_policy WHERE polrelid = 'public.device_tokens'::regclass)
		AND NOT has_any_column_privilege(public.skadia_db_role('skadia_request'), 'public.device_tokens', 'SELECT,INSERT,UPDATE')
		AND NOT has_table_privilege(public.skadia_db_role('skadia_request'), 'public.device_tokens', 'DELETE')
		AND to_regprocedure('public.skadia_register_push_device(text,text,text)') IS NULL
		AND NOT EXISTS (SELECT FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_push'))
		AND NOT EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name = 'device_tokens')
		AND NOT EXISTS (SELECT FROM pg_class AS c CROSS JOIN LATERAL aclexplode(c.relacl) AS a
			WHERE c.oid = 'public.device_tokens'::regclass AND a.grantee <> c.relowner)
		AND NOT EXISTS (SELECT FROM pg_attribute AS att CROSS JOIN LATERAL aclexplode(att.attacl) AS a
			WHERE att.attrelid = 'public.device_tokens'::regclass)
		AND NOT EXISTS (SELECT FROM pg_namespace AS n CROSS JOIN LATERAL aclexplode(n.nspacl) AS a
			WHERE n.nspname = 'public' AND a.grantee::regrole::text LIKE 'skadia\_push\_%')`

// pushDeviceRulesTx opens a transaction on the test database that is rolled
// back after the test, with small helpers bound to it.
type pushDeviceRulesTx struct {
	t  *testing.T
	tx pgx.Tx
}

func newPushDeviceRulesTx(t *testing.T) pushDeviceRulesTx {
	t.Helper()
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return pushDeviceRulesTx{t: t, tx: tx}
}

func (p pushDeviceRulesTx) exec(sql string, args ...any) {
	p.t.Helper()
	if _, err := p.tx.Exec(p.t.Context(), sql, args...); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
}

func (p pushDeviceRulesTx) assert(sql string, args ...any) {
	p.t.Helper()
	var ok bool
	if err := p.tx.QueryRow(p.t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		p.t.Fatalf("expected true: %s (%v)", sql, err)
	}
}

func (p pushDeviceRulesTx) text(sql string, args ...any) string {
	p.t.Helper()
	var value string
	if err := p.tx.QueryRow(p.t.Context(), sql, args...).Scan(&value); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
	return value
}

// attempt runs sql in a nested transaction that is always rolled back.
func (p pushDeviceRulesTx) attempt(sql string, args ...any) error {
	p.t.Helper()
	nested, err := p.tx.Begin(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	_, runErr := nested.Exec(p.t.Context(), sql, args...)
	if err := nested.Rollback(p.t.Context()); err != nil {
		p.t.Fatal(err)
	}
	return runErr
}

// denied expects a permission error, never an empty result.
func (p pushDeviceRulesTx) denied(sql string, args ...any) {
	p.t.Helper()
	err := p.attempt(sql, args...)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
		p.t.Fatalf("expected a permission error: %s (%v)", sql, err)
	}
}

// pushDeviceRulesRefused expects err to be a refusal of the migration: its
// message starts with prefix, and its hint names every given part and says
// that nothing was changed.
func pushDeviceRulesRefused(t *testing.T, err error, prefix string, named ...string) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || !strings.Contains(pgErr.Message, prefix) {
		t.Fatalf("expected a refusal with %q: %v", prefix, err)
	}
	if !strings.HasSuffix(pgErr.Hint, "nothing was changed.") {
		t.Fatalf("the refusal needs a hint that ends with \"nothing was changed.\": %q (%s)", pgErr.Hint, pgErr.Message)
	}
	for _, part := range named {
		if !strings.Contains(pgErr.Hint, part) {
			t.Fatalf("the hint must name %q: %q (%s)", part, pgErr.Hint, pgErr.Message)
		}
	}
}

// as runs fn under the request role bound to account and restores the owner.
func (p pushDeviceRulesTx) as(account string, fn func()) {
	p.t.Helper()
	p.exec(`SAVEPOINT request_account`)
	testdb.SetRequestAccount(p.t, p.tx, account)
	fn()
	p.exec(`ROLLBACK TO SAVEPOINT request_account`)
}

// register calls the registration function as account and keeps the result.
func (p pushDeviceRulesTx) register(account, token, platform, name string) {
	p.t.Helper()
	p.exec(`SAVEPOINT registration`)
	testdb.SetRequestAccount(p.t, p.tx, account)
	p.exec(`SELECT public.skadia_register_push_device($1, $2, $3)`, token, platform, name)
	// Leave the role and the account, keep the row.
	p.exec(`RESET ROLE`)
	p.exec(`SELECT set_config('app.current_user_id', '', true)`)
	p.exec(`RELEASE SAVEPOINT registration`)
}

func (p pushDeviceRulesTx) accounts(n int) []string {
	p.t.Helper()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = uuid.NewString()
		p.exec(`INSERT INTO users (id,username,registration_source) VALUES ($1,$1::uuid::text,'test')`, ids[i])
	}
	return ids
}

func pushDeviceRulesRole(t *testing.T, kind string) string {
	t.Helper()
	return pgx.Identifier{"synthetic_push_" + kind + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]}.Sanitize()
}

func TestMigration_PushDeviceRequestRules_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "push_device_request_rules")
	p := newPushDeviceRulesTx(t)
	ids := p.accounts(2)
	a, b := ids[0], ids[1]

	// The state the migration runner installed is the reference.
	installed := p.text(pushDeviceRulesState)
	p.exec(down)
	p.assert(pushDeviceRulesAbsent)
	p.exec(up)
	if got := p.text(pushDeviceRulesState); got != installed {
		t.Fatalf("a replayed upgrade differs from the installed state:\ninstalled %s\nreplayed  %s", installed, got)
	}

	p.assert(`SELECT NOT has_table_privilege(r, 'public.device_tokens', 'SELECT')
		AND (SELECT bool_and(has_column_privilege(r, 'public.device_tokens', attname, 'SELECT')) AND count(*) = 7
			FROM pg_attribute WHERE attrelid = 'public.device_tokens'::regclass AND attnum > 0 AND NOT attisdropped)
		AND has_table_privilege(r, 'public.device_tokens', 'DELETE')
		AND NOT has_any_column_privilege(r, 'public.device_tokens', 'INSERT,UPDATE,REFERENCES')
		AND NOT has_table_privilege(r, 'public.device_tokens', 'TRUNCATE,TRIGGER')
		AND has_function_privilege(r, 'public.skadia_register_push_device(text,text,text)', 'EXECUTE')
		FROM public.skadia_db_role('skadia_request') AS role(r)`)
	p.assert(`SELECT NOT (o.rolcanlogin OR o.rolinherit OR o.rolsuper OR o.rolcreatedb OR o.rolcreaterole
			OR o.rolreplication OR o.rolbypassrls)
		AND NOT EXISTS (SELECT FROM pg_auth_members WHERE member = o.oid OR roleid = o.oid)
		AND NOT has_table_privilege(o.oid, 'public.device_tokens', 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
		AND (SELECT bool_and(has_column_privilege(o.oid, 'public.device_tokens', attname, 'SELECT')
				AND has_column_privilege(o.oid, 'public.device_tokens', attname, 'INSERT') = (attname NOT IN ('id', 'created_at'))
				AND has_column_privilege(o.oid, 'public.device_tokens', attname, 'UPDATE') = (attname <> 'token')
				AND NOT has_column_privilege(o.oid, 'public.device_tokens', attname, 'REFERENCES'))
			FROM pg_attribute WHERE attrelid = 'public.device_tokens'::regclass AND attnum > 0 AND NOT attisdropped)
		AND NOT has_any_column_privilege(o.oid, 'public.users', 'SELECT,INSERT,UPDATE,REFERENCES')
		AND NOT has_schema_privilege(o.oid, 'public', 'CREATE')
		AND (SELECT count(*) = 1 FROM pg_proc WHERE proowner = o.oid)
		AND NOT EXISTS (SELECT FROM pg_class WHERE relowner = o.oid)
		AND (SELECT proowner = o.oid AND prosecdef AND proconfig = ARRAY['search_path=pg_catalog, pg_temp']
				AND prorettype = 'void'::regtype AND NOT EXISTS (SELECT FROM aclexplode(proacl) WHERE grantee = 0)
			FROM pg_proc WHERE oid = 'public.skadia_register_push_device(text,text,text)'::regprocedure)
		FROM pg_roles AS o WHERE o.rolname = public.skadia_db_role('skadia_push')`)
	p.assert(`SELECT (SELECT relrowsecurity AND NOT relforcerowsecurity FROM pg_class WHERE oid = 'public.device_tokens'::regclass)
		AND (SELECT count(*) = 4 FROM pg_policy WHERE polrelid = 'public.device_tokens'::regclass)
		AND (SELECT NOT polpermissive AND polcmd = '*' FROM pg_policy WHERE polname = 'request_push_device_account')
		AND (SELECT NOT was_enabled FROM public.skadia_previous_request_rls WHERE relation_name = 'device_tokens')`)

	// A new token, the same account again, another account, and back.
	p.register(a, "synthetic-token-1", "ios", "First phone")
	first := p.text(`SELECT jsonb_build_array(id, created_at)::text FROM device_tokens WHERE token = 'synthetic-token-1'`)
	p.assert(`SELECT count(*) = 1 AND bool_and(user_id = $1 AND platform = 'ios' AND device_name = 'First phone'
		AND last_used_at IS NOT NULL) FROM device_tokens WHERE token = 'synthetic-token-1'`, a)
	// Move the stored row into the past so that kept and fresh times differ.
	p.exec(`UPDATE device_tokens SET created_at = created_at - interval '1 day', last_used_at = last_used_at - interval '1 day'
		WHERE token = 'synthetic-token-1'`)
	kept := p.text(`SELECT jsonb_build_array(id, created_at)::text FROM device_tokens WHERE token = 'synthetic-token-1'`)
	p.register(a, "synthetic-token-1", "android", "Renamed phone")
	p.assert(`SELECT count(*) = 1 AND bool_and(jsonb_build_array(id, created_at)::text = $2 AND user_id = $1
		AND platform = 'ios' AND device_name = 'Renamed phone' AND last_used_at > created_at)
		FROM device_tokens WHERE token = 'synthetic-token-1'`, a, kept)
	p.register(b, "synthetic-token-1", "android", "Other phone")
	p.assert(`SELECT count(*) = 1 AND bool_and(user_id = $1 AND platform = 'android' AND device_name = 'Other phone'
		AND id <> ($2::jsonb->>0)::uuid AND created_at > ($2::jsonb->>1)::timestamptz)
		FROM device_tokens WHERE token = 'synthetic-token-1'`, b, kept)
	second := p.text(`SELECT id::text FROM device_tokens WHERE token = 'synthetic-token-1'`)
	p.register(a, "synthetic-token-1", "ios", "First phone again")
	p.assert(`SELECT count(*) = 1 AND bool_and(user_id = $1 AND platform = 'ios' AND id <> $2::uuid
		AND id <> ($3::jsonb->>0)::uuid AND id <> ($4::jsonb->>0)::uuid)
		FROM device_tokens WHERE token = 'synthetic-token-1'`, a, second, first, kept)
	p.register(b, "synthetic-token-2", "android", "Second phone")

	// Each account lists and removes only its own registrations, also
	// without an account filter in the statement.
	for _, row := range [][2]string{{a, "synthetic-token-1"}, {b, "synthetic-token-2"}, {a, "synthetic-token-1"}} {
		p.as(row[0], func() {
			p.assert(`SELECT count(*) = 1 AND bool_and(user_id = $1 AND token = $2)
				FROM (SELECT id, user_id, token, platform, device_name, created_at, last_used_at
					FROM device_tokens WHERE token LIKE 'synthetic-token-%') AS listed`, row[0], row[1])
			tag, err := p.tx.Exec(t.Context(), `DELETE FROM device_tokens WHERE token LIKE 'synthetic-token-%' AND token <> $1`, row[1])
			if err != nil || tag.RowsAffected() != 0 {
				t.Fatalf("removing another account's registration must reach no row: %v (%v)", tag, err)
			}
			p.denied(`INSERT INTO device_tokens (user_id, token, platform) VALUES ($1, 'synthetic-token-3', 'ios')`, row[0])
			p.denied(`UPDATE device_tokens SET device_name = 'changed'`)
			p.denied(`SELECT count(*) FROM users`)
			if err := p.attempt(`SELECT public.skadia_register_push_device('synthetic-token-4', 'desktop', 'Unknown')`); err == nil ||
				!strings.Contains(err.Error(), "device_tokens_platform_check") {
				t.Fatalf("the platform check of the table must hold inside the function: %v", err)
			}
		})
	}
	p.assert(`SELECT count(*) = 2 FROM device_tokens WHERE token LIKE 'synthetic-token-%'`)
	p.as(b, func() {
		tag, err := p.tx.Exec(t.Context(), `DELETE FROM device_tokens WHERE token = 'synthetic-token-2'`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("an account must be able to remove its own registration: %v (%v)", tag, err)
		}
	})
	// Without an account the function refuses, and the role sees no row.
	p.as("", func() {
		p.denied(`SELECT public.skadia_register_push_device('synthetic-token-5', 'ios', 'Unbound')`)
		p.assert(`SELECT NOT EXISTS (SELECT id FROM device_tokens)`)
	})
	// Only the request role may register: neither everyone nor the owner's login.
	other := pushDeviceRulesRole(t, "caller")
	p.exec(`CREATE ROLE ` + other)
	p.exec(`SAVEPOINT other_caller`)
	p.exec(`SELECT set_config('app.current_user_id', $1, true)`, a)
	p.exec(`SET LOCAL ROLE ` + other)
	p.denied(`SELECT public.skadia_register_push_device('synthetic-token-6', 'ios', 'Other caller')`)
	p.exec(`ROLLBACK TO SAVEPOINT other_caller`)

	// A function that lost its owner must stop, not run with wider rights.
	p.exec(`SAVEPOINT lost_owner`)
	p.exec(`ALTER FUNCTION public.skadia_register_push_device(text,text,text) OWNER TO CURRENT_USER`)
	p.as(a, func() {
		err := p.attempt(`SELECT public.skadia_register_push_device('synthetic-token-7', 'ios', 'Lost owner')`)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" ||
			!strings.Contains(pgErr.Message, "must run as its own database role") || pgErr.Hint == "" {
			t.Fatalf("a function without its owner must refuse with a hint: %v", err)
		}
	})
	p.exec(`ROLLBACK TO SAVEPOINT lost_owner`)

	// The owner still reaches every row, and deleting an account removes its registrations.
	p.assert(`SELECT count(*) = 1 FROM device_tokens WHERE user_id = $1`, a)
	p.exec(`DELETE FROM users WHERE id = $1`, a)
	p.assert(`SELECT count(*) = 1 AND bool_and(user_id = $1) FROM device_tokens WHERE token LIKE 'synthetic-token-%'`, b)

	p.exec(down)
	p.assert(pushDeviceRulesAbsent)
	p.exec(up)
	if got := p.text(pushDeviceRulesState); got != installed {
		t.Fatalf("the second upgrade differs from the installed state:\ninstalled %s\nupgraded  %s", installed, got)
	}
}

func TestMigration_PushDeviceRequestRules_RefusesOtherStartingStates(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "push_device_request_rules")
	fixture := testdb.OpenOwn(t)
	var request, owner string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text,
		public.skadia_db_role('skadia_push')::text`).Scan(&request, &owner); err != nil {
		t.Fatal(err)
	}
	requestName, ownerName := request, owner
	request, owner = pgx.Identifier{request}.Sanitize(), pgx.Identifier{owner}.Sanitize()
	other := pushDeviceRulesRole(t, "other")
	otherName := strings.Trim(other, `"`)
	for name, c := range map[string]struct {
		setup string
		named []string
	}{
		"request role may sign in":            {`ALTER ROLE ` + request + ` LOGIN`, []string{requestName}},
		"request role bypasses row security":  {`ALTER ROLE ` + request + ` BYPASSRLS`, []string{requestName}},
		"request role owns the table":         {`CREATE ROLE ` + other + `; ALTER TABLE public.device_tokens OWNER TO ` + other + `; GRANT ` + other + ` TO ` + request, []string{requestName, otherName}},
		"column is missing":                   {`ALTER TABLE public.device_tokens RENAME COLUMN device_name TO synthetic_name`, nil},
		"rollback note is present":            {`INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled) VALUES ('device_tokens', false)`, []string{"skadia_previous_request_rls"}},
		"function name is taken":              {`CREATE FUNCTION public.skadia_register_push_device(integer) RETURNS void LANGUAGE sql AS 'SELECT'`, nil},
		"owner role name is taken":            {`CREATE ROLE ` + owner, []string{ownerName}},
		"row security already on":             {`ALTER TABLE public.device_tokens ENABLE ROW LEVEL SECURITY`, nil},
		"row security forced":                 {`ALTER TABLE public.device_tokens FORCE ROW LEVEL SECURITY`, nil},
		"dormant read rule for everyone":      {`CREATE POLICY synthetic_open ON public.device_tokens FOR SELECT TO PUBLIC USING (true)`, []string{"synthetic_open for PUBLIC"}},
		"dormant deny rule for everyone":      {`CREATE POLICY synthetic_deny ON public.device_tokens AS RESTRICTIVE FOR SELECT TO PUBLIC USING (false)`, []string{"synthetic_deny for PUBLIC"}},
		"dormant rule for the request role":   {`CREATE POLICY synthetic_request ON public.device_tokens FOR SELECT TO ` + request + ` USING (platform = 'ios')`, []string{"synthetic_request for " + requestName}},
		"dormant rule for another role":       {`CREATE ROLE ` + other + `; CREATE POLICY synthetic_other ON public.device_tokens FOR DELETE TO ` + other + ` USING (true)`, []string{"synthetic_other for " + otherName}},
		"another role reads the table":        {`CREATE ROLE ` + other + `; GRANT SELECT ON public.device_tokens TO ` + other, []string{otherName}},
		"another role reads a column":         {`CREATE ROLE ` + other + `; GRANT SELECT (platform) ON public.device_tokens TO ` + other, []string{otherName}},
		"another role removes rows":           {`CREATE ROLE ` + other + `; GRANT DELETE ON public.device_tokens TO ` + other, []string{otherName}},
		"another role changes a column":       {`CREATE ROLE ` + other + `; GRANT UPDATE (device_name) ON public.device_tokens TO ` + other, []string{otherName}},
		"everyone reads the table":            {`GRANT SELECT ON public.device_tokens TO PUBLIC`, []string{"PUBLIC"}},
		"everyone reads a column":             {`GRANT SELECT (platform) ON public.device_tokens TO PUBLIC`, []string{"PUBLIC"}},
		"everyone and another role read":      {`CREATE ROLE ` + other + `; GRANT SELECT ON public.device_tokens TO PUBLIC, ` + other, []string{"PUBLIC, " + otherName}},
		"request role reads a column already": {`GRANT SELECT (platform) ON public.device_tokens TO ` + request, []string{requestName}},
		"request role removes rows already":   {`GRANT DELETE ON public.device_tokens TO ` + request, []string{requestName}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPushDeviceRulesTx(t)
			p.exec(down)
			p.exec(c.setup)
			before := p.text(pushDeviceRulesState)
			pushDeviceRulesRefused(t, p.attempt(up), "Cannot bind push device registrations", c.named...)
			if after := p.text(pushDeviceRulesState); after != before {
				t.Fatalf("a refused upgrade changed the database:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// Turning row security on stops only for roles that would lose rows: a role
// that bypasses row security keeps them, and a privilege that reaches no row
// is not affected. Such grants stay through upgrade and rollback.
func TestMigration_PushDeviceRequestRules_KeepsHarmlessGrants(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "push_device_request_rules")
	other := pushDeviceRulesRole(t, "kept")
	for name, c := range map[string]struct{ setup, kept string }{
		"reader that bypasses row security": {
			`CREATE ROLE ` + other + ` BYPASSRLS; GRANT SELECT ON public.device_tokens TO ` + other,
			`SELECT has_table_privilege($1, 'public.device_tokens', 'SELECT')`,
		},
		"references only": {
			`CREATE ROLE ` + other + `; GRANT REFERENCES ON public.device_tokens TO ` + other,
			`SELECT has_table_privilege($1, 'public.device_tokens', 'REFERENCES')
				AND NOT has_any_column_privilege($1, 'public.device_tokens', 'SELECT')`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPushDeviceRulesTx(t)
			for _, sql := range []string{down, c.setup, up, down, up} {
				p.exec(sql)
			}
			p.assert(c.kept, strings.Trim(other, `"`))
		})
	}
}

// An installation may give new functions to a role by default. The
// registration function must not inherit that, and the default must stay.
func TestMigration_PushDeviceRequestRules_IgnoresDefaultFunctionGrants(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "push_device_request_rules")
	p := newPushDeviceRulesTx(t)
	other := pushDeviceRulesRole(t, "default")
	p.exec(down)
	p.exec(`CREATE ROLE ` + other)
	p.exec(`ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO ` + other)
	defaults := p.text(`SELECT COALESCE(jsonb_agg(to_jsonb(d) ORDER BY d.oid), '[]')::text FROM pg_default_acl AS d`)
	for range 2 {
		p.exec(up)
		p.assert(`SELECT NOT has_function_privilege($1, 'public.skadia_register_push_device(text,text,text)', 'EXECUTE')
			AND has_function_privilege(public.skadia_db_role('skadia_request'),
				'public.skadia_register_push_device(text,text,text)', 'EXECUTE')`, strings.Trim(other, `"`))
		if got := p.text(`SELECT COALESCE(jsonb_agg(to_jsonb(d) ORDER BY d.oid), '[]')::text FROM pg_default_acl AS d`); got != defaults {
			t.Fatal("the upgrade changed the default privileges of the installation")
		}
		p.exec(down)
	}
}

// A migration role without superuser rights that owns the table and may
// create roles ends in the same state, and rolls it back. The name of the
// role may need quoting.
func TestMigration_PushDeviceRequestRules_OrdinaryMigrationRole(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "push_device_request_rules")
	for _, kind := range []string{"migrator", "Mixed.Migrator"} {
		t.Run(kind, func(t *testing.T) {
			p := newPushDeviceRulesTx(t)
			ids := p.accounts(2)
			a, b := ids[0], ids[1]
			migrator := pushDeviceRulesRole(t, kind)
			p.exec(down)
			p.exec(`CREATE ROLE ` + migrator + ` NOLOGIN NOSUPERUSER NOBYPASSRLS CREATEROLE`)
			p.exec(`GRANT USAGE, CREATE ON SCHEMA public TO ` + migrator + ` WITH GRANT OPTION`)
			p.exec(`GRANT SELECT, INSERT, DELETE ON public.skadia_previous_request_rls TO ` + migrator)
			p.exec(`ALTER TABLE public.device_tokens OWNER TO ` + migrator)
			for range 2 {
				p.exec(`SET LOCAL ROLE ` + migrator)
				p.exec(up)
				p.exec(`RESET ROLE`)
				p.assert(`SELECT has_function_privilege(public.skadia_db_role('skadia_request'), f.oid, 'EXECUTE')
					AND pg_get_userbyid(f.proowner) = public.skadia_db_role('skadia_push')
					AND NOT EXISTS (SELECT FROM aclexplode(f.proacl) AS a WHERE a.grantee NOT IN (
						f.proowner, public.skadia_db_role('skadia_request')::regrole))
					AND NOT has_schema_privilege(public.skadia_db_role('skadia_push'), 'public', 'CREATE')
					AND NOT pg_has_role(m.oid, public.skadia_db_role('skadia_push'), 'SET')
					AND NOT pg_has_role(m.oid, public.skadia_db_role('skadia_push'), 'USAGE')
					AND pg_get_userbyid(c.relowner) = m.rolname
					FROM pg_proc AS f, pg_roles AS m, pg_class AS c
					WHERE f.oid = 'public.skadia_register_push_device(text,text,text)'::regprocedure
						AND m.rolname = $1 AND c.oid = 'public.device_tokens'::regclass`,
					strings.Trim(migrator, `"`))
				p.register(a, "synthetic-token-1", "ios", "First phone")
				p.register(b, "synthetic-token-1", "android", "Other phone")
				p.as(b, func() { p.assert(`SELECT count(id) = 1 FROM device_tokens WHERE token = 'synthetic-token-1'`) })
				p.as(a, func() { p.assert(`SELECT count(id) = 0 FROM device_tokens WHERE token = 'synthetic-token-1'`) })
				// The ordinary owner still reaches every row.
				p.exec(`SET LOCAL ROLE ` + migrator)
				p.exec(`DELETE FROM public.device_tokens WHERE token = 'synthetic-token-1'`)
				p.exec(down)
				p.exec(`RESET ROLE`)
				p.assert(`SELECT NOT EXISTS (SELECT FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_push'))
					AND to_regprocedure('public.skadia_register_push_device(text,text,text)') IS NULL
					AND NOT (SELECT relrowsecurity FROM pg_class WHERE oid = 'public.device_tokens'::regclass)`)
			}
		})
	}
}

// pushDeviceRulesReceiptWithoutGrants replaces the recorded grants of the
// receipt with a value of another shape.
const pushDeviceRulesReceiptWithoutGrants = `
	DO $$
	DECLARE
		marker CONSTANT text := 'Skadia push device request rules v1: ';
		saved text;
	BEGIN
		SELECT obj_description(oid, 'pg_policy') INTO STRICT saved FROM pg_policy
		WHERE polrelid = 'public.device_tokens'::regclass AND polname = 'request_push_device_account';
		EXECUTE format('COMMENT ON POLICY request_push_device_account ON public.device_tokens IS %L',
			marker || (substr(saved, length(marker) + 1)::jsonb || '{"installed_acl": 7}')::text);
	END
	$$`

func TestMigration_PushDeviceRequestRules_RollbackRefusesChanges(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "push_device_request_rules")
	fixture := testdb.OpenOwn(t)
	var requestName, ownerName string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text,
		public.skadia_db_role('skadia_push')::text`).Scan(&requestName, &ownerName); err != nil {
		t.Fatal(err)
	}
	request, owner := pgx.Identifier{requestName}.Sanitize(), pgx.Identifier{ownerName}.Sanitize()
	other := pushDeviceRulesRole(t, "later")
	otherName := strings.Trim(other, `"`)
	const fn = `public.skadia_register_push_device(text,text,text)`
	for name, c := range map[string]struct {
		change string
		named  []string
	}{
		"request role may sign in":     {`ALTER ROLE ` + request + ` LOGIN`, []string{requestName}},
		"account rule changed":         {`ALTER POLICY request_push_device_account ON public.device_tokens USING (true)`, []string{"request_push_device_account for " + requestName}},
		"account rule given to all":    {`ALTER POLICY request_push_device_account ON public.device_tokens TO PUBLIC`, []string{"request_push_device_account for PUBLIC"}},
		"read rule changed":            {`ALTER POLICY request_push_device_read ON public.device_tokens USING (platform = 'ios')`, []string{"request_push_device_read for " + requestName}},
		"delete rule removed":          {`DROP POLICY request_push_device_delete ON public.device_tokens`, []string{"request_push_device_delete (missing)"}},
		"delete rule has a comment":    {`COMMENT ON POLICY request_push_device_delete ON public.device_tokens IS 'synthetic'`, []string{"Remove the comment from these policies: request_push_device_delete for " + requestName}},
		"registration rule changed":    {`ALTER POLICY push_device_registration ON public.device_tokens USING (platform = 'ios')`, []string{"push_device_registration for " + ownerName}},
		"registration rule given away": {`ALTER POLICY push_device_registration ON public.device_tokens TO ` + request, []string{"the policy is push_device_registration for " + requestName}},
		"registration rule for all":    {`ALTER POLICY push_device_registration ON public.device_tokens TO PUBLIC`, []string{"the policy is push_device_registration for PUBLIC"}},
		"request grant taken away":     {`REVOKE SELECT (token) ON public.device_tokens FROM ` + request, []string{"for: " + requestName + "."}},
		"request grant may be passed":  {`GRANT SELECT (token) ON public.device_tokens TO ` + request + ` WITH GRANT OPTION`, []string{"for: " + requestName + "."}},
		"request role may write":       {`GRANT UPDATE (device_name) ON public.device_tokens TO ` + request, []string{"for: " + requestName + "."}},
		"owner grant taken away":       {`REVOKE UPDATE (platform) ON public.device_tokens FROM ` + owner, []string{"for: " + ownerName + "."}},
		"owner may remove rows":        {`GRANT DELETE ON public.device_tokens TO ` + owner, []string{"for: " + ownerName + "."}},
		"later rule":                   {`CREATE POLICY synthetic_later ON public.device_tokens FOR SELECT TO PUBLIC USING (true)`, []string{"synthetic_later for PUBLIC"}},
		"later rule for another role":  {`CREATE ROLE ` + other + `; CREATE POLICY synthetic_later ON public.device_tokens FOR SELECT TO ` + other + ` USING (true)`, []string{"synthetic_later for " + otherName}},
		"later grant":                  {`CREATE ROLE ` + other + `; GRANT SELECT ON public.device_tokens TO ` + other, []string{"for: " + otherName + "."}},
		"later column grant":           {`GRANT SELECT (platform) ON public.device_tokens TO PUBLIC`, []string{"for: PUBLIC."}},
		"later rule and later grants":  {`CREATE ROLE ` + other + `; CREATE POLICY synthetic_later ON public.device_tokens FOR SELECT TO PUBLIC USING (true); GRANT SELECT ON public.device_tokens TO PUBLIC, ` + other, []string{"synthetic_later for PUBLIC", "for: PUBLIC, " + otherName + "."}},
		"row security forced":          {`ALTER TABLE public.device_tokens FORCE ROW LEVEL SECURITY`, nil},
		"row security off":             {`ALTER TABLE public.device_tokens DISABLE ROW LEVEL SECURITY`, nil},
		"receipt removed":              {`COMMENT ON POLICY request_push_device_account ON public.device_tokens IS NULL`, []string{"request_push_device_account"}},
		"receipt malformed":            {`COMMENT ON POLICY request_push_device_account ON public.device_tokens IS 'Skadia push device request rules v1: {'`, []string{"request_push_device_account"}},
		"receipt names another role":   {`COMMENT ON POLICY request_push_device_account ON public.device_tokens IS 'Skadia push device request rules v1: {"version": 1, "role": "Synthetic.Role", "owner": "synthetic"}'`, []string{`"Synthetic.Role"`, requestName}},
		"receipt without grants":       {pushDeviceRulesReceiptWithoutGrants, []string{requestName, ownerName}},
		"rollback note removed":        {`DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'device_tokens'`, []string{"skadia_previous_request_rls"}},
		"rollback note says protected": {`UPDATE public.skadia_previous_request_rls SET was_enabled = true WHERE relation_name = 'device_tokens'`, []string{"skadia_previous_request_rls"}},
		"function owner changed":       {`ALTER FUNCTION ` + fn + ` OWNER TO CURRENT_USER`, []string{"owned by " + ownerName + " and"}},
		"function body changed": {`CREATE OR REPLACE FUNCTION public.skadia_register_push_device(
				p_token text, p_platform text, p_device_name text) RETURNS void LANGUAGE plpgsql SECURITY DEFINER
			SET search_path = pg_catalog, pg_temp AS 'BEGIN END'`, []string{"body and settings"}},
		"function runs as its caller":  {`ALTER FUNCTION ` + fn + ` SECURITY INVOKER`, []string{"body and settings"}},
		"function search path changed": {`ALTER FUNCTION ` + fn + ` SET search_path = public`, []string{"body and settings"}},
		"function given to everyone":   {`GRANT EXECUTE ON FUNCTION ` + fn + ` TO PUBLIC`, []string{"executable by PUBLIC, "}},
		"function taken from requests": {`REVOKE EXECUTE ON FUNCTION ` + fn + ` FROM ` + request, []string{"executable by " + ownerName + ","}},
		"function taken from everyone": {`REVOKE EXECUTE ON FUNCTION ` + fn + ` FROM ` + request + `, ` + owner, []string{"executable by nobody,"}},
		"function removed":             {`DROP FUNCTION ` + fn, []string{"skadia_register_push_device", ownerName}},
		"owner role lost its mark":     {`COMMENT ON ROLE ` + owner + ` IS NULL`, []string{ownerName, "Skadia database role for "}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPushDeviceRulesTx(t)
			p.exec(c.change)
			before := p.text(pushDeviceRulesState)
			pushDeviceRulesRefused(t, p.attempt(down), "Cannot roll back push device registrations", c.named...)
			if after := p.text(pushDeviceRulesState); after != before {
				t.Fatalf("a refused rollback changed the database:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// Exercise the real runner's bookkeeping: a refused upgrade must leave the
// previous version clean and nothing of the migration behind.
func TestMigration_PushDeviceRequestRules_RefusalKeepsVersionClean(t *testing.T) {
	ctx := t.Context()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	for _, e := range entries {
		if number, topic, ok := strings.Cut(e.Name(), "_"); ok && topic == "push_device_request_rules.up.sql" {
			if version, err = strconv.ParseInt(number, 10, 64); err != nil {
				t.Fatal(err)
			}
		}
	}
	if version == 0 {
		t.Fatal("migration file not found")
	}
	admin := testdb.OpenOwn(t)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "skadia_test_" + hex.EncodeToString(suffix[:])
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+ident); err != nil {
			t.Errorf("drop synthetic migration database: %v", err)
		}
	})
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var actualDB string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actualDB); err != nil || actualDB != name {
		t.Fatalf("unexpected synthetic migration database %q: %v", actualDB, err)
	}
	// The miniature schema is enough for the refusal, not for successful DDL:
	// this database has no request role.
	if _, err := pool.Exec(ctx, `
		CREATE TABLE public.schema_migrations (version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
		CREATE FUNCTION public.skadia_db_role(base text) RETURNS name LANGUAGE sql IMMUTABLE
			AS $$ SELECT (base || '_' || current_database())::name $$;
		CREATE TABLE public.device_tokens (id uuid)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.schema_migrations VALUES ($1, false)`, version-1); err != nil {
		t.Fatal(err)
	}
	if err := migrate.Run(ctx, pool); err == nil || !strings.Contains(err.Error(), "Cannot bind push device registrations: incompatible request role") {
		t.Fatalf("expected the upgrade to be refused, got %v", err)
	}
	var count, current int64
	var dirty, unchanged bool
	if err := pool.QueryRow(ctx, `
		SELECT count(*), max(version), bool_or(dirty),
			NOT EXISTS (SELECT FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_push'))
			AND NOT (SELECT relrowsecurity FROM pg_class WHERE oid = 'public.device_tokens'::regclass)
			AND to_regprocedure('public.skadia_register_push_device(text,text,text)') IS NULL
		FROM public.schema_migrations`).Scan(&count, &current, &dirty, &unchanged); err != nil {
		t.Fatal(err)
	}
	if count != 1 || current != version-1 || dirty || !unchanged {
		t.Fatalf("refusal changed schema or version: rows=%d version=%d dirty=%v unchanged=%v", count, current, dirty, unchanged)
	}
}
