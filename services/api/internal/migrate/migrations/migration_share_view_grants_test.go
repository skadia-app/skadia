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

const shareCheckFunction = "public.skadia_current_user_can_view_access_scope(uuid)"

// shareViewGrantsFixture has one access scope per state a share can be in, each
// with a shared segment, inside a transaction that the test rolls back.
type shareViewGrantsFixture struct {
	t        *testing.T
	tx       pgx.Tx
	up, down string

	owner, gone, viewer, other, stranger string
	scopes                               map[string]string
}

var shareViewGrantsScopes = []string{"account", "deletedOwner", "link", "organization", "other", "revokedGrant", "revokedScope"}

func newShareViewGrantsFixture(t *testing.T) *shareViewGrantsFixture {
	t.Helper()
	tx, err := migrationTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
	f := &shareViewGrantsFixture{t: t, tx: tx, scopes: map[string]string{}}
	f.up, f.down = migrationSQLFilesByTopic(t, "share_view_grants")
	for _, id := range []*string{&f.owner, &f.gone, &f.viewer, &f.other, &f.stranger} {
		*id = uuid.NewString()
		f.exec(`INSERT INTO users (id, username, email) VALUES ($1::uuid, $1::text, $1::text || '@example.test')`, *id)
	}
	for _, name := range shareViewGrantsScopes {
		f.scopes[name] = uuid.NewString()
		switch name {
		case "organization":
			f.exec(`INSERT INTO object_access_scopes (id, owner_kind, owner_ref, scope_kind, created_at)
				VALUES ($1, 'organization', 'org:share-view-grants', 'system', now() - interval '1 hour')`, f.scopes[name])
		case "deletedOwner":
			f.userScope(name, f.gone)
		default:
			f.userScope(name, f.owner)
		}
		creator := f.owner
		if name == "deletedOwner" {
			creator = f.gone
		}
		f.exec(`INSERT INTO segments (created_by, name, segment_type, visibility, access_scope_id)
			VALUES ($1, $2, 'standard', 'shared', $3)`, creator, name, f.scopes[name])
	}
	for _, name := range []string{"account", "deletedOwner", "organization", "revokedGrant", "revokedScope"} {
		f.userGrant(name, f.viewer)
	}
	f.userGrant("other", f.other)
	f.exec(`INSERT INTO object_access_grants (access_scope_id, principal_kind, link_token_hash, created_at)
		VALUES ($1, 'link_token', 'sha256:share-view-grants', now() - interval '1 hour')`, f.scopes["link"])
	f.exec(`UPDATE object_access_grants SET revoked_at = now() WHERE access_scope_id = $1`, f.scopes["revokedGrant"])
	f.exec(`UPDATE object_access_scopes SET revoked_at = now() WHERE id = $1`, f.scopes["revokedScope"])
	f.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, f.gone)
	return f
}

func (f *shareViewGrantsFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.tx.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *shareViewGrantsFixture) userScope(name, owner string) {
	f.t.Helper()
	f.exec(`INSERT INTO object_access_scopes (id, owner_kind, owner_user_id, scope_kind, created_by, created_at)
		VALUES ($1, 'user', $2, 'manual', $2, now() - interval '1 hour')`, f.scopes[name], owner)
}

func (f *shareViewGrantsFixture) userGrant(scope, user string) {
	f.t.Helper()
	f.exec(`INSERT INTO object_access_grants (access_scope_id, principal_kind, principal_user_id, created_at)
		VALUES ($1, 'user', $2, now() - interval '1 hour')`, f.scopes[scope], user)
}

func (f *shareViewGrantsFixture) strings(sql string, args ...any) []string {
	f.t.Helper()
	rows, err := f.tx.Query(f.t.Context(), sql, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return got
}

// refused runs sql in a savepoint and returns the error of the database.
func (f *shareViewGrantsFixture) refused(sql string) *pgconn.PgError {
	f.t.Helper()
	sp, err := f.tx.Begin(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer sp.Rollback(f.t.Context()) //nolint:errcheck
	_, err = sp.Exec(f.t.Context(), sql)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		f.t.Fatalf("%.60s: error %v, want one of the database", sql, err)
	}
	return pgErr
}

// refusedAfter makes a change and then runs sql, both in a savepoint, and
// returns the error of sql. Neither is left behind.
func (f *shareViewGrantsFixture) refusedAfter(change, sql string) *pgconn.PgError {
	f.t.Helper()
	sp, err := f.tx.Begin(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	defer sp.Rollback(f.t.Context()) //nolint:errcheck
	if _, err := sp.Exec(f.t.Context(), change); err != nil {
		f.t.Fatalf("%.80s: %v", change, err)
	}
	_, err = sp.Exec(f.t.Context(), sql)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		f.t.Fatalf("after %.80s: error %v, want one of the database", change, err)
	}
	return pgErr
}

// wantRefusal checks that err is a refusal of the migration itself, with a hint
// that says nothing was changed.
func (f *shareViewGrantsFixture) wantRefusal(when string, err *pgconn.PgError) {
	f.t.Helper()
	if err.Code != "P0001" || !strings.HasSuffix(err.Hint, "nothing was changed.") {
		f.t.Errorf("%s: %s %s (hint %q), want a refusal of the migration with a hint", when, err.Code, err.Message, err.Hint)
	}
}

// functionSource returns the body of the function.
func (f *shareViewGrantsFixture) functionSource() string {
	f.t.Helper()
	var source string
	if err := f.tx.QueryRow(f.t.Context(), `SELECT prosrc FROM pg_proc WHERE oid = $1::regprocedure`, shareCheckFunction).Scan(&source); err != nil {
		f.t.Fatal(err)
	}
	return source
}

// wantReaders checks what the restricted roles see: the scopes the function
// accepts for each account and, where the role reads segments, the shared
// segments behind them.
func (f *shareViewGrantsFixture) wantReaders(when string) {
	f.t.Helper()
	all := []string{"account", "link", "organization", "other", "revokedGrant", "revokedScope"}
	accounts := []struct {
		name, id         string
		scopes, segments []string
	}{
		{"viewer", f.viewer, []string{"account", "organization"}, []string{"account", "organization"}},
		{"other", f.other, []string{"other"}, []string{"other"}},
		{"stranger", f.stranger, nil, nil},
		{"owner", f.owner, nil, all},
		{"deleted owner", f.gone, nil, []string{"deletedOwner"}},
		{"nobody", "", nil, nil},
	}
	scopeIDs := make([]string, 0, len(shareViewGrantsScopes))
	for _, name := range shareViewGrantsScopes {
		scopeIDs = append(scopeIDs, f.scopes[name])
	}
	for _, role := range []string{"skadia_readonly", "skadia_sql_agent", "skadia_request"} {
		for _, account := range accounts {
			f.exec(`SELECT set_config('app.current_user_id', $1, true), set_config('app.sql_agent_areas', 'activities', true),
				set_config('role', public.skadia_db_role($2), true)`, account.id, role)
			scopes := f.strings(`
				SELECT name FROM unnest($1::text[], $2::uuid[]) AS scope(name, id)
				WHERE public.skadia_current_user_can_view_access_scope(id) ORDER BY name`, shareViewGrantsScopes, scopeIDs)
			if !slices.Equal(scopes, account.scopes) {
				f.t.Errorf("%s, %s, %s: function accepts %v, want %v", when, role, account.name, scopes, account.scopes)
			}
			if role != "skadia_request" {
				segments := f.strings(`SELECT name FROM segments WHERE created_by = ANY($1::uuid[]) ORDER BY name`, []string{f.owner, f.gone})
				if !slices.Equal(segments, account.segments) {
					f.t.Errorf("%s, %s, %s: sees segments %v, want %v", when, role, account.name, segments, account.segments)
				}
			}
			f.exec(`RESET ROLE`)
		}
	}
}

// functionState describes the function apart from its body.
func (f *shareViewGrantsFixture) functionState() string {
	f.t.Helper()
	var state string
	if err := f.tx.QueryRow(f.t.Context(), `
		SELECT jsonb_build_array(pg_get_userbyid(proowner), prosecdef, provolatile, proconfig, proacl::text,
			pg_get_function_identity_arguments(p.oid), prorettype::regtype, lanname)::text
		FROM pg_proc p JOIN pg_language l ON l.oid = p.prolang WHERE p.oid = $1::regprocedure`, shareCheckFunction).Scan(&state); err != nil {
		f.t.Fatal(err)
	}
	return state
}

func (f *shareViewGrantsFixture) viewExists() bool {
	f.t.Helper()
	var exists bool
	if err := f.tx.QueryRow(f.t.Context(), `SELECT to_regclass('public.skadia_view_grants') IS NOT NULL`).Scan(&exists); err != nil {
		f.t.Fatal(err)
	}
	return exists
}

// viewOwnerAndGrantees returns who owns the view and who else has a right on it.
func (f *shareViewGrantsFixture) viewOwnerAndGrantees() (string, []string) {
	f.t.Helper()
	var owner string
	if err := f.tx.QueryRow(f.t.Context(), `SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.skadia_view_grants'::regclass`).Scan(&owner); err != nil {
		f.t.Fatal(err)
	}
	return owner, f.strings(`
		SELECT DISTINCT CASE WHEN acl.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(acl.grantee) END
		FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) AS acl
		WHERE c.oid = 'public.skadia_view_grants'::regclass AND acl.grantee <> c.relowner`)
}

// The restricted roles see the same shares with the view as with the function
// that checked the conditions itself, in every state of a scope, and the
// migration changes nothing about the function but its body.
func TestMigration_ShareViewGrants_ReadersSeeTheSameBothWays(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	before := f.functionState()
	f.wantReaders("with the view")

	f.exec(f.down)
	if f.viewExists() {
		t.Fatal("the view is left after going back")
	}
	if got := f.functionState(); got != before {
		t.Errorf("going back changed the function:\n got %s\nwant %s", got, before)
	}
	// The body is the one of the migration that wrote it last.
	earlier, _ := migrationSQLFilesByTopic(t, "deleted_account_segments")
	_, body, found := strings.Cut(earlier, "FUNCTION public.skadia_current_user_can_view_access_scope(")
	_, body, opened := strings.Cut(body, "AS $$")
	body, _, closed := strings.Cut(body, "$$;")
	if source := f.functionSource(); !found || !opened || !closed || source != body {
		t.Errorf("body after going back:\n%s\nwant the earlier one:\n%s", f.functionSource(), body)
	}
	f.wantReaders("without the view")

	f.exec(f.up)
	if got := f.functionState(); got != before {
		t.Errorf("applying again changed the function:\n got %s\nwant %s", got, before)
	}
	f.wantReaders("with the view again")
}

// Only the owner of the function reads the view, also where an installation
// grants rights on new objects by default.
func TestMigration_ShareViewGrants_NobodyElseReadsTheView(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	f.exec(f.down)
	var reader string
	if err := f.tx.QueryRow(t.Context(), `SELECT quote_ident(public.skadia_db_role('skadia_readonly'))`).Scan(&reader); err != nil {
		t.Fatal(err)
	}
	f.exec(`ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO PUBLIC, ` + reader)
	f.exec(f.up)

	var functionOwner string
	if err := f.tx.QueryRow(t.Context(), `SELECT pg_get_userbyid(proowner) FROM pg_proc WHERE oid = $1::regprocedure`, shareCheckFunction).Scan(&functionOwner); err != nil {
		t.Fatal(err)
	}
	if owner, grantees := f.viewOwnerAndGrantees(); owner != functionOwner || len(grantees) != 0 {
		t.Errorf("view belongs to %s with rights for %v; want the owner of the function, %s, and nobody else", owner, grantees, functionOwner)
	}
	for _, role := range []string{"skadia_readonly", "skadia_sql_agent", "skadia_request", "skadia_tiles", "skadia_stream"} {
		f.exec(`SELECT set_config('app.current_user_id', $1, true), set_config('role', public.skadia_db_role($2), true)`, f.viewer, role)
		if err := f.refused(`SELECT count(*) FROM public.skadia_view_grants`); err.Code != "42501" {
			t.Errorf("%s reads the view: %v, want permission denied", role, err)
		}
		f.exec(`RESET ROLE`)
	}
	f.wantReaders("with default rights of the installation")
}

// The view follows the function to its owner, whatever role runs the
// migration, so that the function can read it. The name has capitals and a
// dot, which must not be compared as text.
func TestMigration_ShareViewGrants_ViewBelongsToTheFunctionOwner(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	f.exec(f.down)
	name := "Share.Owner_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	owner := pgx.Identifier{name}.Sanitize()
	f.exec(`CREATE ROLE ` + owner + ` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	f.exec(`GRANT SELECT ON public.object_access_scopes, public.object_access_grants, public.users TO ` + owner)
	f.exec(`GRANT EXECUTE ON FUNCTION public.skadia_account_active(uuid) TO ` + owner)
	f.exec(`ALTER FUNCTION ` + shareCheckFunction + ` OWNER TO ` + owner)
	before := f.functionState()
	f.wantReaders("function of another role, without the view")

	f.exec(f.up)
	if got, grantees := f.viewOwnerAndGrantees(); got != name || len(grantees) != 0 {
		t.Errorf("view belongs to %s with rights for %v; want %s and nobody else", got, grantees, name)
	}
	if got := f.functionState(); got != before {
		t.Errorf("the migration changed the function:\n got %s\nwant %s", got, before)
	}
	f.wantReaders("function of another role, with the view")

	// The owner of the function has to read what the view reads.
	f.exec(f.down)
	f.exec(`REVOKE SELECT ON public.users FROM ` + owner)
	err := f.refused(f.up)
	f.wantRefusal("owner without a right on users", err)
	if !strings.Contains(err.Message, owner) || !strings.Contains(err.Message, "users") {
		t.Errorf("owner without a right on users: %s, want role and table named", err.Message)
	}
	f.exec(`GRANT SELECT ON public.users TO ` + owner)
	f.exec(`ALTER TABLE public.users ENABLE ROW LEVEL SECURITY`)
	f.wantRefusal("owner under row security on users", f.refused(f.up))
	if f.viewExists() {
		t.Error("a refused migration left the view")
	}
}

// Without the function there is nothing to move: the migration says so and
// changes nothing, in both directions.
func TestMigration_ShareViewGrants_RefusesWithoutTheFunction(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	moveAway := `ALTER FUNCTION ` + shareCheckFunction + ` RENAME TO skadia_share_check_moved_away`
	f.wantRefusal("going back without the function", f.refusedAfter(moveAway, f.down))
	if !f.viewExists() {
		t.Error("a refused step back dropped the view")
	}
	f.exec(f.down)
	f.wantRefusal("applying without the function", f.refusedAfter(moveAway, f.up))
	if f.viewExists() {
		t.Error("a refused migration left the view")
	}
}

// A function that somebody changed is not overwritten, in neither direction:
// the body the migration writes would undo the change without a word.
func TestMigration_ShareViewGrants_RefusesAChangedFunction(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	changes := map[string]string{
		"another body": `CREATE OR REPLACE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id uuid)
			RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$ SELECT false $$`,
		"rights of the caller": `ALTER FUNCTION ` + shareCheckFunction + ` SECURITY INVOKER`,
		"another volatility":   `ALTER FUNCTION ` + shareCheckFunction + ` VOLATILE`,
		"another search path":  `ALTER FUNCTION ` + shareCheckFunction + ` SET search_path = pg_catalog, public, pg_temp`,
		"a setting of its own": `ALTER FUNCTION ` + shareCheckFunction + ` SET statement_timeout = '1s'`,
		"another language": `CREATE OR REPLACE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id uuid)
			RETURNS boolean LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$ BEGIN RETURN false; END $$`,
	}
	withView := f.functionSource()
	for name, change := range changes {
		f.wantRefusal("going back with "+name, f.refusedAfter(change, f.down))
	}
	if !f.viewExists() || f.functionSource() != withView {
		t.Error("a refused step back changed the view or the function")
	}

	f.exec(f.down)
	earlier := f.functionSource()
	for name, change := range changes {
		f.wantRefusal("applying with "+name, f.refusedAfter(change, f.up))
	}
	if f.viewExists() || f.functionSource() != earlier {
		t.Error("a refused migration changed the view or the function")
	}

	// Only the layout of the body may differ.
	f.exec(`CREATE OR REPLACE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id uuid)
		RETURNS boolean LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$ ` +
		strings.Join(strings.Fields(earlier), " ") + ` $$`)
	f.exec(f.up)
	f.wantReaders("after a body that was laid out differently")
}

// The migration names what stands in its way before it creates anything: a
// name that is taken, and a role that cannot act for the owner of the function.
// The role that runs it has capitals and a dot in its name.
func TestMigration_ShareViewGrants_RefusesWhatStandsInItsWay(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	f.exec(f.down)
	f.wantRefusal("name of the view in use", f.refusedAfter(`CREATE TABLE public.skadia_view_grants (id int)`, f.up))
	f.wantRefusal("name of the view in use by a type", f.refusedAfter(`CREATE TYPE public.skadia_view_grants AS ENUM ('a')`, f.up))

	suffix := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	owner := pgx.Identifier{"Share.Owner_" + suffix}.Sanitize()
	runner := pgx.Identifier{"Share.Runner_" + suffix}.Sanitize()
	f.exec(`CREATE ROLE ` + owner + ` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	f.exec(`CREATE ROLE ` + runner + ` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	f.exec(`GRANT SELECT ON public.object_access_scopes, public.object_access_grants, public.users TO ` + owner)
	f.exec(`GRANT EXECUTE ON FUNCTION public.skadia_account_active(uuid) TO ` + owner)
	f.exec(`GRANT CREATE ON SCHEMA public TO ` + runner + `, ` + owner)
	f.exec(`ALTER FUNCTION ` + shareCheckFunction + ` OWNER TO ` + owner)
	err := f.refusedAfter(`SET LOCAL ROLE `+runner, f.up)
	f.wantRefusal("role that cannot act for the owner of the function", err)
	if !strings.Contains(err.Message, runner) || !strings.Contains(err.Message, owner) {
		t.Errorf("role that cannot act for the owner: %s, want both roles named", err.Message)
	}
	if f.viewExists() {
		t.Error("a refused migration left the view")
	}

	// As a member of the owner it goes through, and back.
	f.exec(`GRANT ` + owner + ` TO ` + runner + ` WITH INHERIT TRUE, SET TRUE`)
	f.exec(`SET LOCAL ROLE ` + runner)
	f.exec(f.up)
	f.exec(`RESET ROLE`)
	if got, grantees := f.viewOwnerAndGrantees(); got != "Share.Owner_"+suffix || len(grantees) != 0 {
		t.Errorf("view belongs to %s with rights for %v; want %s and nobody else", got, grantees, owner)
	}
	f.wantReaders("applied by a member of the owner")
	f.exec(`SET LOCAL ROLE ` + runner)
	f.exec(f.down)
	f.exec(`RESET ROLE`)
	f.wantReaders("taken back by a member of the owner")
}

// The migration runs under a database user whose name has capitals and a dot.
func TestMigration_ShareViewGrants_RunsUnderAUserWithCapitals(t *testing.T) {
	f := newShareViewGrantsFixture(t)
	before := f.functionState()
	runner := pgx.Identifier{"Share.Admin_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")}.Sanitize()
	f.exec(`CREATE ROLE ` + runner + ` NOLOGIN SUPERUSER`)
	f.exec(`SET LOCAL ROLE ` + runner)
	f.exec(f.down)
	f.exec(f.up)
	f.exec(`RESET ROLE`)
	var functionOwner string
	if err := f.tx.QueryRow(t.Context(), `SELECT pg_get_userbyid(proowner) FROM pg_proc WHERE oid = $1::regprocedure`, shareCheckFunction).Scan(&functionOwner); err != nil {
		t.Fatal(err)
	}
	if owner, grantees := f.viewOwnerAndGrantees(); owner != functionOwner || len(grantees) != 0 {
		t.Errorf("view belongs to %s with rights for %v; want the owner of the function, %s, and nobody else", owner, grantees, functionOwner)
	}
	if got := f.functionState(); got != before {
		t.Errorf("the migration changed the function:\n got %s\nwant %s", got, before)
	}
	f.wantReaders("applied by a user with capitals in the name")
}
