package migrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const accountProfileObjects = `
	SELECT pg_catalog.to_regclass('public.skadia_account_profile') IS NOT NULL,
	       pg_catalog.to_regprocedure('public.skadia_account_profile_guard()') IS NOT NULL,
	       pg_catalog.to_regclass('pg_temp.skadia_account_profile_expected') IS NULL
	   AND pg_catalog.to_regprocedure('pg_temp.skadia_account_profile_guard_expected()') IS NULL`

// accountProfileFixture starts from the schema without the profile objects and
// with default privileges that would open every new view and function.
type accountProfileFixture struct {
	t        *testing.T
	tx       pgx.Tx
	up, down string
	request  string
	// others are the restricted roles that must never read the profile.
	others []string
	// spare is the quoted name of a role that exists in no database yet.
	spare  string
	before string
}

func newAccountProfileFixture(t *testing.T) *accountProfileFixture {
	t.Helper()
	f := &accountProfileFixture{t: t, spare: pgx.Identifier{"synthetic_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()}
	f.up, f.down = migrationSQLFilesByTopic(t, "request_account_profile")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	f.tx = tx
	f.exec(f.down)

	f.others = make([]string, 3)
	if err := tx.QueryRow(ctx, `
		SELECT public.skadia_db_role('skadia_request'), public.skadia_db_role('skadia_readonly'),
		       public.skadia_db_role('skadia_sql_agent'), public.skadia_db_role('skadia_tiles')`).
		Scan(&f.request, &f.others[0], &f.others[1], &f.others[2]); err != nil {
		t.Fatal(err)
	}
	for _, role := range f.others {
		f.exec("ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO PUBLIC, " + pgx.Identifier{role}.Sanitize())
		f.exec("ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO PUBLIC, " + pgx.Identifier{role}.Sanitize())
	}
	f.before = f.usersState()
	return f
}

func (f *accountProfileFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.tx.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

// usersState is everything of public.users the migration must leave alone.
func (f *accountProfileFixture) usersState() string {
	f.t.Helper()
	var state string
	if err := f.tx.QueryRow(f.t.Context(), `
		SELECT jsonb_build_object(
			'rel', jsonb_build_array(c.relowner, c.relacl, c.relrowsecurity, c.relforcerowsecurity),
			'columns', (SELECT jsonb_agg(jsonb_build_array(a.attname, a.attacl) ORDER BY a.attnum)
			            FROM pg_catalog.pg_attribute a
			            WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped),
			'policies', (SELECT count(*) FROM pg_catalog.pg_policy WHERE polrelid = c.oid))::text
		FROM pg_catalog.pg_class c WHERE c.oid = 'public.users'::regclass`).Scan(&state); err != nil {
		f.t.Fatal(err)
	}
	return state
}

// rolledBack runs step in a savepoint and discards its changes.
func (f *accountProfileFixture) rolledBack(step func(sp pgx.Tx)) {
	f.t.Helper()
	sp, err := f.tx.Begin(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() {
		if err := sp.Rollback(f.t.Context()); err != nil {
			f.t.Fatal(err)
		}
	}()
	step(sp)
}

type accountProfileRow struct {
	zone   string
	height *int
}

// read selects the profile as role, bound to account. An empty role is the
// owner of the schema.
func (f *accountProfileFixture) read(q pgx.Tx, role, account string) (row *accountProfileRow, err error) {
	f.t.Helper()
	ctx := f.t.Context()
	err = pgx.BeginFunc(ctx, q, func(sp pgx.Tx) error {
		if _, err := sp.Exec(ctx, `SELECT pg_catalog.set_config('app.current_user_id', $1, true)`, account); err != nil {
			return err
		}
		if role != "" {
			if _, err := sp.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
				return err
			}
		}
		rows, err := sp.Query(ctx, `SELECT timezone, height_cm FROM public.skadia_account_profile`)
		if err != nil {
			return err
		}
		found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (got accountProfileRow, err error) {
			err = r.Scan(&got.zone, &got.height)
			return got, err
		})
		if err != nil {
			return err
		}
		if len(found) > 1 {
			f.t.Fatalf("profile of %s has %d rows", account, len(found))
		}
		if len(found) == 1 {
			row = &found[0]
		}
		_, err = sp.Exec(ctx, "RESET ROLE")
		return err
	})
	return row, err
}

func (f *accountProfileFixture) wantRow(q pgx.Tx, account uuid.UUID, zone string, height int) {
	f.t.Helper()
	got, err := f.read(q, f.request, account.String())
	if err != nil || got == nil || got.zone != zone || (got.height == nil) != (height == 0) || (height != 0 && *got.height != height) {
		f.t.Fatalf("profile of %s = %+v (%v), want %s and height %d", account, got, err, zone, height)
	}
}

// wantSQLState fails unless err is a database error with this code, and
// returns its message and hint.
func wantSQLState(t *testing.T, err error, code, what string) (message, hint string) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != code {
		t.Fatalf("%s: error = %v, want SQLSTATE %s", what, err, code)
	}
	return pgErr.Message, pgErr.Hint
}

// assertInstalled checks the shape and the privileges of both objects.
func (f *accountProfileFixture) assertInstalled() {
	f.t.Helper()
	var ok bool
	err := f.tx.QueryRow(f.t.Context(), `
		SELECT has_table_privilege($1::name, c.oid, 'SELECT')
		   AND NOT has_table_privilege($1::name, c.oid, 'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER')
		   AND has_function_privilege($1::name, p.oid, 'EXECUTE')
		   AND NOT has_any_column_privilege($1::name, 'public.users', 'SELECT,INSERT,UPDATE,REFERENCES')
		   AND NOT has_table_privilege($1::name, 'public.users', 'DELETE,TRUNCATE,TRIGGER')
		   AND NOT EXISTS (
		       SELECT FROM unnest($2::name[]) AS other(role)
		       WHERE has_table_privilege(other.role, c.oid, 'SELECT')
		          OR has_any_column_privilege(other.role, c.oid, 'SELECT')
		          OR has_function_privilege(other.role, p.oid, 'EXECUTE'))
		   AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) WHERE grantee = 0)
		   AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(p.proacl) WHERE grantee = 0)
		   AND c.relowner = p.proowner AND NOT p.prosecdef
		   AND c.reloptions @> ARRAY['security_barrier=true', 'security_invoker=false']
		   AND (SELECT array_agg(attname::text || ' ' || format_type(atttypid, atttypmod) ORDER BY attnum)
		        FROM pg_catalog.pg_attribute
		        WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped) = ARRAY['timezone text', 'height_cm integer']
		FROM pg_catalog.pg_class c CROSS JOIN pg_catalog.pg_proc p
		WHERE c.oid = 'public.skadia_account_profile'::regclass
		  AND p.oid = 'public.skadia_account_profile_guard()'::regprocedure`, f.request, f.others).Scan(&ok)
	if err != nil || !ok {
		f.t.Fatalf("account profile shape or privileges invalid: ok=%v err=%v", ok, err)
	}
	if got := f.usersState(); got != f.before {
		f.t.Fatalf("public.users changed:\n got %s\nwant %s", got, f.before)
	}
}

func (f *accountProfileFixture) assertObjects(view, guard bool) {
	f.t.Helper()
	var gotView, gotGuard, noLeftovers bool
	if err := f.tx.QueryRow(f.t.Context(), accountProfileObjects).Scan(&gotView, &gotGuard, &noLeftovers); err != nil {
		f.t.Fatal(err)
	}
	if gotView != view || gotGuard != guard || !noLeftovers {
		f.t.Fatalf("view=%v guard=%v no comparison leftovers=%v; want view=%v guard=%v and no leftovers",
			gotView, gotGuard, noLeftovers, view, guard)
	}
}

func TestMigration_RequestAccountProfile_RoundTripAndAccountBoundary(t *testing.T) {
	f := newAccountProfileFixture(t)
	ctx := t.Context()
	accountA, accountB, unknown := uuid.New(), uuid.New(), uuid.New()
	f.exec(`INSERT INTO public.users (id, username, registration_source, timezone, height_cm)
	        VALUES ($1, $1::uuid::text, 'test', 'Pacific/Kiritimati', 171),
	               ($2, $2::uuid::text, 'test', 'Etc/GMT+12', NULL)`, accountA, accountB)

	f.assertObjects(false, false)
	f.exec(f.up)
	f.assertObjects(true, true)
	f.assertInstalled()

	f.wantRow(f.tx, accountA, "Pacific/Kiritimati", 171)
	f.wantRow(f.tx, accountB, "Etc/GMT+12", 0)
	f.wantRow(f.tx, accountA, "Pacific/Kiritimati", 171)
	// A filter of the reader cannot reach another account's row.
	var foreign int
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `SELECT pg_catalog.set_config('app.current_user_id', $1, true)`, accountA.String()); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{f.request}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		if err := sp.QueryRow(ctx, `SELECT count(*) FROM public.skadia_account_profile
			WHERE timezone = 'Etc/GMT+12' OR height_cm IS NULL`).Scan(&foreign); err != nil {
			t.Fatal(err)
		}
		// The table itself stays closed.
		_, err := sp.Exec(ctx, `SELECT timezone FROM public.users`)
		wantSQLState(t, err, "42501", "request role reading users")
	})
	if foreign != 0 {
		t.Fatalf("account A reached %d foreign profile rows", foreign)
	}
	if row, err := f.read(f.tx, f.request, unknown.String()); err != nil || row != nil {
		t.Fatalf("account without a row = %+v (%v), want no row", row, err)
	}

	for _, tc := range []struct{ name, role, account string }{
		{"no account", f.request, ""},
		{"nil account", f.request, uuid.Nil.String()},
		{"owner", "", accountA.String()},
		{"readonly role", f.others[0], accountA.String()},
		{"SQL agent role", f.others[1], accountA.String()},
		{"tile role", f.others[2], accountA.String()},
	} {
		row, err := f.read(f.tx, tc.role, tc.account)
		wantSQLState(t, err, "42501", tc.name)
		if row != nil {
			t.Fatalf("%s read %+v", tc.name, row)
		}
	}
	// Without a bound account no row is ever returned. The guard refuses as
	// soon as a row is compared with its key; a filter that leaves no row to
	// compare can make the result empty instead.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `UPDATE public.users SET height_cm = 170 WHERE height_cm IS NULL;
			SELECT pg_catalog.set_config('app.current_user_id', '', true);
			SET LOCAL ROLE `+pgx.Identifier{f.request}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		for _, filter := range []string{"", " WHERE height_cm IS NULL", " WHERE height_cm = 171"} {
			var rows int
			err := pgx.BeginFunc(ctx, sp, func(read pgx.Tx) error {
				return read.QueryRow(ctx, `SELECT count(*) FROM public.skadia_account_profile`+filter).Scan(&rows)
			})
			if err == nil && rows == 0 && filter != "" {
				continue
			}
			wantSQLState(t, err, "42501", "unbound read"+filter)
		}
	})
	// A later grant to another role opens nothing: the guard still refuses.
	f.rolledBack(func(sp pgx.Tx) {
		other := pgx.Identifier{f.others[0]}.Sanitize()
		if _, err := sp.Exec(ctx, "GRANT SELECT ON public.skadia_account_profile TO "+other+
			"; GRANT EXECUTE ON FUNCTION public.skadia_account_profile_guard() TO "+other); err != nil {
			t.Fatal(err)
		}
		_, err := f.read(sp, f.others[0], accountA.String())
		if message, _ := wantSQLState(t, err, "42501", "granted readonly role"); message != "Account profile requires a bound request account" {
			t.Fatalf("granted readonly role was not refused by the guard: %v", err)
		}
	})

	// Row security that is switched on later is not bypassed.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `ALTER TABLE public.users ENABLE ROW LEVEL SECURITY`); err != nil {
			t.Fatal(err)
		}
		_, err := f.read(sp, f.request, accountA.String())
		if _, hint := wantSQLState(t, err, "0A000", "row security enabled later"); hint == "" {
			t.Fatal("refusal for later row security has no hint")
		}
	})
	// A policy without row security protects nothing and changes nothing.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `CREATE POLICY synthetic_dormant ON public.users USING (false)`); err != nil {
			t.Fatal(err)
		}
		row, err := f.read(sp, f.request, accountA.String())
		if err != nil || row == nil || row.zone != "Pacific/Kiritimati" {
			t.Fatalf("profile with a dormant users policy = %+v (%v)", row, err)
		}
	})
	// A request role that owns users through a membership would bypass row
	// security without the guard noticing it.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `CREATE ROLE `+f.spare+` NOLOGIN; ALTER TABLE public.users OWNER TO `+f.spare+
			`; GRANT `+f.spare+` TO `+pgx.Identifier{f.request}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		_, err := f.read(sp, f.request, accountA.String())
		wantSQLState(t, err, "0A000", "request role inherits the owner of users")
	})

	f.exec(f.down)
	f.assertObjects(false, false)
	if got := f.usersState(); got != f.before {
		t.Fatalf("downgrade changed public.users:\n got %s\nwant %s", got, f.before)
	}
	f.exec(f.up)
	f.assertInstalled()
	f.wantRow(f.tx, accountA, "Pacific/Kiritimati", 171)
}

func TestMigration_RequestAccountProfile_RefusesUnsuitableInstallation(t *testing.T) {
	f := newAccountProfileFixture(t)
	ctx := t.Context()
	request := pgx.Identifier{f.request}.Sanitize()
	// hint is a part of the hint that leads to the cause.
	for _, tc := range []struct{ name, prepare, hint string }{
		{"row security on users", `ALTER TABLE public.users ENABLE ROW LEVEL SECURITY`, "row-level security"},
		{"forced row security on users", `ALTER TABLE public.users FORCE ROW LEVEL SECURITY`, "FORCE"},
		{"request role reads a users column", `GRANT SELECT (username) ON public.users TO ` + request, f.request},
		{"request role updates users", `GRANT UPDATE ON public.users TO ` + request, f.request},
		{"request role inserts into users", `GRANT INSERT ON public.users TO ` + request, f.request},
		{"request role deletes from users", `GRANT DELETE ON public.users TO ` + request, f.request},
		{"request role truncates users", `GRANT TRUNCATE ON public.users TO ` + request, f.request},
		{"request role references a users column", `GRANT REFERENCES (id) ON public.users TO ` + request, f.request},
		{"request role creates triggers on users", `GRANT TRIGGER ON public.users TO ` + request, f.request},
		{"request role maintains users", `GRANT MAINTAIN ON public.users TO ` + request, f.request},
		{"everyone reads a users column", `GRANT SELECT (username) ON public.users TO PUBLIC`, "through: PUBLIC."},
		{"request role inherits a users privilege", `CREATE ROLE ` + f.spare + ` NOLOGIN; GRANT DELETE ON public.users TO ` +
			f.spare + `; GRANT ` + f.spare + ` TO ` + request, "through: " + strings.Trim(f.spare, `"`) + "."},
		{"request role inherits the owner of users", `CREATE ROLE ` + f.spare + ` NOLOGIN; ALTER TABLE public.users OWNER TO ` +
			f.spare + `; GRANT ` + f.spare + ` TO ` + request, "membership"},
		{"request role cannot name itself", `REVOKE EXECUTE ON FUNCTION public.skadia_db_role(text, text) FROM PUBLIC, ` + request, "skadia_db_role"},
		{"view name is taken", `CREATE VIEW public.skadia_account_profile AS SELECT 1 AS synthetic`, "Rename or drop"},
		{"guard name is taken", `CREATE FUNCTION public.skadia_account_profile_guard() RETURNS int LANGUAGE sql AS 'SELECT 1'`, "Rename or drop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.rolledBack(func(sp pgx.Tx) {
				if _, err := sp.Exec(ctx, tc.prepare); err != nil {
					t.Fatal(err)
				}
				var before, after string
				state := `SELECT (SELECT count(*) FROM pg_catalog.pg_class WHERE relnamespace = 'public'::regnamespace)::text
					|| ' ' || (SELECT count(*) FROM pg_catalog.pg_proc WHERE pronamespace = 'public'::regnamespace)::text`
				if err := sp.QueryRow(ctx, state).Scan(&before); err != nil {
					t.Fatal(err)
				}
				// The savepoint stands for the transaction of the migration runner.
				err := pgx.BeginFunc(ctx, sp, func(run pgx.Tx) error {
					_, err := run.Exec(ctx, f.up)
					return err
				})
				message, hint := wantSQLState(t, err, "0A000", tc.name)
				if !strings.HasPrefix(message, "Cannot install account profile: ") || !strings.Contains(hint, tc.hint) ||
					!strings.HasSuffix(hint, "Nothing was changed.") {
					t.Fatalf("refusal = %q with hint %q, want a hint with %q", message, hint, tc.hint)
				}
				if err := sp.QueryRow(ctx, state).Scan(&after); err != nil || after != before {
					t.Fatalf("refused installation left objects: %s, was %s (%v)", after, before, err)
				}
			})
		})
	}

	// What does not concern the request role does not stop the installation:
	// another role's privilege on users and a policy without row security.
	f.rolledBack(func(sp pgx.Tx) {
		account := uuid.New()
		if _, err := sp.Exec(ctx, `GRANT SELECT ON public.users TO `+pgx.Identifier{f.others[0]}.Sanitize()+`;
			CREATE POLICY synthetic_dormant ON public.users USING (false)`); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Exec(ctx, `INSERT INTO public.users (id, username, registration_source, timezone, height_cm)
			VALUES ($1, $1::uuid::text, 'test', 'Pacific/Chatham', 182), ($2, $2::uuid::text, 'test', 'UTC', 150)`,
			account, uuid.New()); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Exec(ctx, f.up); err != nil {
			t.Fatalf("installation with a foreign users privilege and a dormant policy: %v", err)
		}
		f.wantRow(sp, account, "Pacific/Chatham", 182)
		var rows int
		err := pgx.BeginFunc(ctx, sp, func(read pgx.Tx) error {
			if _, err := read.Exec(ctx, `SELECT pg_catalog.set_config('app.current_user_id', $1, true)`, account.String()); err != nil {
				return err
			}
			if _, err := read.Exec(ctx, "SET LOCAL ROLE "+request); err != nil {
				return err
			}
			return read.QueryRow(ctx, `SELECT count(*) FROM public.skadia_account_profile`).Scan(&rows)
		})
		if err != nil || rows != 1 {
			t.Fatalf("own profile rows with a foreign users privilege = %d (%v), want 1", rows, err)
		}
	})
}

func TestMigration_RequestAccountProfile_DowngradeRefusesChangedObjects(t *testing.T) {
	f := newAccountProfileFixture(t)
	ctx := t.Context()
	f.exec(f.up)
	request := pgx.Identifier{f.request}.Sanitize()
	other := pgx.Identifier{f.others[0]}.Sanitize()
	const (
		viewPrivileges  = "the privileges on the view changed after the installation"
		viewOptions     = "the options of the view changed after the installation"
		viewDefinition  = "the definition of the view changed after the installation"
		guardPrivileges = "the privileges on the guard changed after the installation"
		guardDefinition = "the definition of the guard changed after the installation"
		dependent       = "another object depends on it"
	)
	// refusal is what the downgrade found. hint is a part of the hint that
	// only this case has, if any.
	for _, tc := range []struct{ name, change, refusal, hint string }{
		{"view granted to another role", `GRANT SELECT ON public.skadia_account_profile TO ` + other, viewPrivileges, ""},
		{"view granted to everyone", `GRANT SELECT ON public.skadia_account_profile TO PUBLIC`, viewPrivileges, ""},
		{"view column granted", `GRANT SELECT (timezone) ON public.skadia_account_profile TO ` + other, viewPrivileges, ""},
		{"view revoked from the request role", `REVOKE SELECT ON public.skadia_account_profile FROM ` + request, viewPrivileges, ""},
		{"view grant made grantable", `GRANT SELECT ON public.skadia_account_profile TO ` + request + ` WITH GRANT OPTION`, viewPrivileges, ""},
		{"view widened for the request role", `GRANT UPDATE ON public.skadia_account_profile TO ` + request, viewPrivileges, ""},
		{"view options changed", `ALTER VIEW public.skadia_account_profile SET (security_barrier = false)`, viewOptions, ""},
		{"view runs as its caller", `ALTER VIEW public.skadia_account_profile SET (security_invoker = true)`, viewOptions, ""},
		{"view replaced", `CREATE OR REPLACE VIEW public.skadia_account_profile
			WITH (security_invoker = false, security_barrier = true) AS
			SELECT u.timezone, u.height_cm FROM public.users AS u
			WHERE u.id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid`, viewDefinition, ""},
		{"view extended", `CREATE OR REPLACE VIEW public.skadia_account_profile
			WITH (security_invoker = false, security_barrier = true) AS
			SELECT u.timezone, u.height_cm, u.locale FROM public.users AS u
			WHERE u.id = (SELECT public.skadia_account_profile_guard())`, viewDefinition, ""},
		{"guard revoked from the request role", `REVOKE EXECUTE ON FUNCTION public.skadia_account_profile_guard() FROM ` + request, guardPrivileges, ""},
		{"guard granted to everyone", `GRANT EXECUTE ON FUNCTION public.skadia_account_profile_guard() TO PUBLIC`, guardPrivileges, ""},
		{"guard replaced", `CREATE OR REPLACE FUNCTION public.skadia_account_profile_guard() RETURNS uuid
			LANGUAGE plpgsql VOLATILE SECURITY INVOKER SET search_path = pg_catalog
			AS $$ BEGIN RETURN NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid; END $$`, guardDefinition, ""},
		{"guard runs as its owner", `ALTER FUNCTION public.skadia_account_profile_guard() SECURITY DEFINER`, guardDefinition, ""},
		{"guard search path changed", `ALTER FUNCTION public.skadia_account_profile_guard() SET search_path = public, pg_catalog`, guardDefinition, ""},
		{"objects have different owners", `CREATE ROLE ` + f.spare + ` NOLOGIN;
			ALTER VIEW public.skadia_account_profile OWNER TO ` + f.spare, "the owner changed after the installation", ""},
		{"view is missing", `DROP VIEW public.skadia_account_profile`, "view or guard is missing", "by hand"},
		// Nothing is dropped together with a foreign object that uses the profile.
		{"another view reads the profile", `CREATE VIEW public.synthetic_profile_reader AS
			SELECT timezone FROM public.skadia_account_profile`, dependent, "synthetic_profile_reader"},
		{"another view calls the guard", `CREATE VIEW public.synthetic_guard_caller AS
			SELECT public.skadia_account_profile_guard() AS account`, dependent, "synthetic_guard_caller"},
		{"a function takes a profile row", `CREATE FUNCTION public.synthetic_profile_zone(public.skadia_account_profile)
			RETURNS text LANGUAGE sql AS 'SELECT $1.timezone'`, dependent, "synthetic_profile_zone"},
		// What was added to the view would be dropped with it.
		{"view got a trigger", `CREATE FUNCTION public.synthetic_profile_trigger() RETURNS trigger
			LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
			CREATE TRIGGER synthetic_profile_trigger INSTEAD OF UPDATE ON public.skadia_account_profile
			FOR EACH ROW EXECUTE FUNCTION public.synthetic_profile_trigger()`,
			"the triggers of the view changed after the installation", ""},
		{"view got another rule", `CREATE RULE synthetic_profile_rule AS ON UPDATE TO public.skadia_account_profile
			DO INSTEAD NOTHING`, "the rules of the view changed after the installation", ""},
		{"view column got a default", `ALTER VIEW public.skadia_account_profile ALTER COLUMN timezone SET DEFAULT 'UTC'`,
			"the column defaults of the view changed after the installation", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.rolledBack(func(sp pgx.Tx) {
				if _, err := sp.Exec(ctx, tc.change); err != nil {
					t.Fatal(err)
				}
				var view, guard, noLeftovers bool
				if err := sp.QueryRow(ctx, accountProfileObjects).Scan(&view, &guard, &noLeftovers); err != nil {
					t.Fatal(err)
				}
				err := pgx.BeginFunc(ctx, sp, func(run pgx.Tx) error {
					_, err := run.Exec(ctx, f.down)
					return err
				})
				message, hint := wantSQLState(t, err, "0A000", tc.name)
				if message != "Cannot remove account profile: "+tc.refusal || !strings.Contains(hint, tc.hint) ||
					!strings.HasSuffix(hint, "Nothing was changed.") {
					t.Fatalf("refusal = %q with hint %q, want %q and a hint with %q", message, hint, tc.refusal, tc.hint)
				}
				var viewAfter, guardAfter bool
				if err := sp.QueryRow(ctx, accountProfileObjects).Scan(&viewAfter, &guardAfter, &noLeftovers); err != nil {
					t.Fatal(err)
				}
				if viewAfter != view || guardAfter != guard || !noLeftovers {
					t.Fatalf("refused downgrade changed objects: view %v->%v guard %v->%v, no leftovers=%v",
						view, viewAfter, guard, guardAfter, noLeftovers)
				}
			})
		})
	}

	// Both objects moved to one new owner are still the installed ones.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `CREATE ROLE `+f.spare+` NOLOGIN;
			ALTER VIEW public.skadia_account_profile OWNER TO `+f.spare+`;
			ALTER FUNCTION public.skadia_account_profile_guard() OWNER TO `+f.spare); err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Exec(ctx, f.down); err != nil {
			t.Fatalf("downgrade after both objects changed owner together: %v", err)
		}
	})
	f.exec(f.down)
	f.assertObjects(false, false)
}

// The database user that owns the schema can have a name that needs quoting.
func TestMigration_RequestAccountProfile_QuotedDatabaseUser(t *testing.T) {
	f := newAccountProfileFixture(t)
	ctx := t.Context()
	account := uuid.New()
	f.exec(`INSERT INTO public.users (id, username, registration_source, timezone, height_cm)
	        VALUES ($1, $1::uuid::text, 'test', 'Pacific/Kiritimati', 171)`, account)
	name := "Synth.Mixed_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	user := pgx.Identifier{name}.Sanitize()
	for _, tc := range []struct{ name, create string }{
		{"superuser", `CREATE ROLE ` + user + ` SUPERUSER NOLOGIN`},
		{"owner of users without superuser rights", `CREATE ROLE ` + user + ` NOLOGIN;
			GRANT USAGE, CREATE ON SCHEMA public TO ` + user + `;
			ALTER TABLE public.users OWNER TO ` + user},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.rolledBack(func(sp pgx.Tx) {
				as := func(sql string) {
					t.Helper()
					if _, err := sp.Exec(ctx, `SET LOCAL ROLE `+user+`; `+strings.TrimRight(strings.TrimSpace(sql), ";")+`; RESET ROLE`); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := sp.Exec(ctx, tc.create); err != nil {
					t.Fatal(err)
				}
				as(f.up)
				var owners []string
				if err := sp.QueryRow(ctx, `SELECT ARRAY[
					(SELECT pg_catalog.pg_get_userbyid(relowner) FROM pg_catalog.pg_class
					 WHERE oid = 'public.skadia_account_profile'::regclass),
					(SELECT pg_catalog.pg_get_userbyid(proowner) FROM pg_catalog.pg_proc
					 WHERE oid = 'public.skadia_account_profile_guard()'::regprocedure)]::text[]`).Scan(&owners); err != nil ||
					owners[0] != name || owners[1] != name {
					t.Fatalf("owners of view and guard = %v (%v), want %s", owners, err, name)
				}
				f.wantRow(sp, account, "Pacific/Kiritimati", 171)
				as(f.down)
				var view, guard, noLeftovers bool
				if err := sp.QueryRow(ctx, accountProfileObjects).Scan(&view, &guard, &noLeftovers); err != nil || view || guard || !noLeftovers {
					t.Fatalf("after the downgrade: view=%v guard=%v no leftovers=%v (%v)", view, guard, noLeftovers, err)
				}
				as(f.up)
				f.wantRow(sp, account, "Pacific/Kiritimati", 171)
			})
		})
	}
}

// A later migration adds a column by replacing the view. That keeps owner and
// privileges, but resets the options unless the statement repeats them. Its
// downgrade has to create the view again, and this migration's downgrade then
// still finds the installed state.
func TestMigration_RequestAccountProfile_ColumnCanBeAppendedAndRemoved(t *testing.T) {
	f := newAccountProfileFixture(t)
	ctx := t.Context()
	f.exec(f.up)
	account := uuid.New()
	f.exec(`INSERT INTO public.users (id, username, registration_source, timezone, height_cm, locale)
	        VALUES ($1, $1::uuid::text, 'test', 'Pacific/Kiritimati', 171, 'it')`, account)
	const extended = `SELECT u.timezone, u.height_cm, u.locale FROM public.users AS u
		WHERE u.id = (SELECT public.skadia_account_profile_guard())`

	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `CREATE OR REPLACE VIEW public.skadia_account_profile AS `+extended); err != nil {
			t.Fatal(err)
		}
		var options []string
		if err := sp.QueryRow(ctx, `SELECT COALESCE(reloptions, '{}') FROM pg_catalog.pg_class
			WHERE oid = 'public.skadia_account_profile'::regclass`).Scan(&options); err != nil || len(options) != 0 {
			t.Fatalf("options after replacing the view without them = %v (%v); the migration comment says they are reset", options, err)
		}
	})

	f.exec(`CREATE OR REPLACE VIEW public.skadia_account_profile
		WITH (security_invoker = false, security_barrier = true) AS ` + extended)
	var locale string
	var kept bool
	err := pgx.BeginFunc(ctx, f.tx, func(sp pgx.Tx) error {
		if _, err := sp.Exec(ctx, `SELECT pg_catalog.set_config('app.current_user_id', $1, true)`, account.String()); err != nil {
			return err
		}
		if _, err := sp.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{f.request}.Sanitize()); err != nil {
			return err
		}
		if err := sp.QueryRow(ctx, `SELECT locale FROM public.skadia_account_profile`).Scan(&locale); err != nil {
			return err
		}
		_, err := sp.Exec(ctx, "RESET ROLE")
		return err
	})
	if err != nil || locale != "it" {
		t.Fatalf("appended column as request role = %q (%v), want it", locale, err)
	}
	if err := f.tx.QueryRow(ctx, `
		SELECT c.reloptions @> ARRAY['security_barrier=true', 'security_invoker=false']
		   AND NOT EXISTS (SELECT FROM unnest($1::name[]) AS other(role) WHERE has_table_privilege(other.role, c.oid, 'SELECT'))
		   AND NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) WHERE grantee = 0)
		FROM pg_catalog.pg_class c WHERE c.oid = 'public.skadia_account_profile'::regclass`, f.others).Scan(&kept); err != nil || !kept {
		t.Fatalf("replacing the view changed options or privileges: kept=%v err=%v", kept, err)
	}

	// The downgrade of the later migration as the comment at the view
	// describes it. The view statements are those of the upgrade itself.
	start := strings.Index(f.up, "    CREATE VIEW public.skadia_account_profile")
	end := strings.LastIndex(f.up, "END\n$install$")
	if start < 0 || end < start || strings.Contains(f.up[start:end], "skadia_account_profile_guard() ") {
		t.Fatal("the upgrade must end with the statements for the view alone")
	}
	removeColumn := func(viewStatements string) string {
		return `DO $remove$
			DECLARE
				request_role CONSTANT name := public.skadia_db_role('skadia_request');
				owner CONSTANT name := (SELECT pg_catalog.pg_get_userbyid(relowner) FROM pg_catalog.pg_class
				                        WHERE oid = 'public.skadia_account_profile'::regclass);
				grantee name;
			BEGIN
				DROP VIEW public.skadia_account_profile RESTRICT;
				` + viewStatements + `
				EXECUTE pg_catalog.format('ALTER VIEW public.skadia_account_profile OWNER TO %I', owner);
			END
			$remove$`
	}
	// Without the revokes the default privileges of the installation stay on
	// the new view, and the downgrade of this migration refuses.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, removeColumn(`
			CREATE VIEW public.skadia_account_profile
			WITH (security_invoker = false, security_barrier = true) AS
			SELECT u.timezone, u.height_cm FROM public.users AS u
			WHERE u.id = (SELECT public.skadia_account_profile_guard());
			EXECUTE pg_catalog.format('GRANT SELECT ON TABLE public.skadia_account_profile TO %I', request_role);`)); err != nil {
			t.Fatal(err)
		}
		err := pgx.BeginFunc(ctx, sp, func(run pgx.Tx) error {
			_, err := run.Exec(ctx, f.down)
			return err
		})
		if message, _ := wantSQLState(t, err, "0A000", "downgrade after an incomplete removal"); !strings.Contains(message, "the privileges on the view") {
			t.Fatalf("downgrade after an incomplete removal refused with %q", message)
		}
	})
	// Both objects may have moved to another owner before.
	f.rolledBack(func(sp pgx.Tx) {
		if _, err := sp.Exec(ctx, `CREATE ROLE `+f.spare+` NOLOGIN;
			ALTER VIEW public.skadia_account_profile OWNER TO `+f.spare+`;
			ALTER FUNCTION public.skadia_account_profile_guard() OWNER TO `+f.spare+`;`+
			removeColumn(f.up[start:end])+`;`+f.down); err != nil {
			t.Fatalf("removing the column and downgrading under another owner: %v", err)
		}
	})
	f.exec(removeColumn(f.up[start:end]))
	f.assertInstalled()
	f.wantRow(f.tx, account, "Pacific/Kiritimati", 171)
	f.exec(f.down)
	f.assertObjects(false, false)
}

func TestMigration_RequestAccountProfile_EachDirectionIsOneStatement(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "request_account_profile")
	for name, sql := range map[string]string{"up": up, "down": down} {
		// Leading comment lines belong to no statement.
		lines := strings.Split(strings.TrimSpace(sql), "\n")
		for len(lines) > 0 && strings.HasPrefix(lines[0], "--") {
			lines = lines[1:]
		}
		header, body, ok := strings.Cut(strings.Join(lines, "\n"), "\n")
		delimiter, isDo := strings.CutPrefix(strings.TrimSpace(header), "DO ")
		if !ok || !isDo || len(delimiter) < 3 || !strings.HasPrefix(delimiter, "$") || !strings.HasSuffix(delimiter, "$") {
			t.Fatalf("%s must begin with a dollar-quoted DO block", name)
		}
		// A refusal then leaves nothing behind, also outside a transaction.
		if _, tail, ok := strings.Cut(body, delimiter); !ok || strings.TrimSpace(tail) != ";" {
			t.Fatalf("%s must not contain statements outside its DO block", name)
		}
	}
}
