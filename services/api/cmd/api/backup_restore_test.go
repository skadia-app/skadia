package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// backupChildEnv holds the arguments of a child process that is the API
// program, "server" for the server.
const backupChildEnv = "SKADIA_TEST_BACKUP_CHILD"

// TestBackupAndRestore saves an installation with scripts/backup-restore.sh,
// removes it with all its roles and restores it, for servers with logins of
// their own and for servers with the login of the owner. The database tools
// run in the container of the test database, as the script does it.
func TestBackupAndRestore(t *testing.T) {
	switch args := os.Getenv(backupChildEnv); args {
	case "":
	case "server":
		serveAccountChild(t, dbaccount.Off) // the configuration replaces the mode
		return
	default:
		os.Exit(runAPI(strings.Fields(args), nil))
	}
	testdb.RequireSafeDSN(t)
	tools := strings.Fields(os.Getenv("SKADIA_TEST_PG_EXEC"))
	if len(tools) == 0 {
		if os.Getenv("CI") != "" {
			t.Fatal("SKADIA_TEST_PG_EXEC has to run a command in the container of the test database")
		}
		t.Skip("requires the test server of scripts/test_db.sh")
	}
	program, err := exec.LookPath(tools[0])
	if err != nil {
		t.Fatal(err)
	}
	tools[0] = program

	// Another installation on the same server.
	neighbour, err := pgxpool.New(t.Context(), installation.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(neighbour.Close)
	want := setupState(t, neighbour)
	t.Run("installation", func(t *testing.T) {
		for name, own := range map[string]bool{"own logins": true, "login of the owner": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				testBackupAndRestore(t, tools, own)
			})
		}
	})
	if !slices.Equal(setupState(t, neighbour), want) {
		t.Error("the other installation has changed")
	}
}

func testBackupAndRestore(t *testing.T, tools []string, own bool) {
	b := newBackupInstallation(t, tools, own)
	b.child("setup")
	db := &database.DB{Pool: b.open(b.name)}
	accounts := seedAccountRestartFixtures(t, db)
	maps, err := os.ReadFile(filepath.Join(modeDir, "maps.sql"))
	if err != nil {
		t.Fatal(err)
	}
	// A restore closes a database that is open to PUBLIC. A role of the
	// operator keeps its rights.
	if _, err := db.Pool.Exec(t.Context(), string(maps)+`;
		SELECT compress_chunk(c, if_not_compressed => true) FROM show_chunks('activity_streams') c;
		GRANT CONNECT ON DATABASE `+b.name+` TO PUBLIC;
		REVOKE CONNECT ON DATABASE `+b.name+` FROM `+dbrole.ForDatabase(dbrole.Readonly, b.name)+`;
		CREATE ROLE `+b.operator+`;
		GRANT SELECT ON devices TO `+b.operator); err != nil {
		t.Fatal(err)
	}
	want := backupState(t, db.Pool)
	if !slices.ContainsFunc(want, func(line string) bool {
		return strings.HasPrefix(line, "compressed chunks ") && line != "compressed chunks 0"
	}) {
		t.Fatal("no compressed chunk to save")
	}

	target := t.TempDir()
	b.refusePrograms("backup", target)
	if left, err := os.ReadDir(target); err != nil || len(left) > 0 {
		t.Fatal("left after a refused backup", left, err)
	}
	if out, ok := b.script("backup", target); !ok || !strings.Contains(out, "ENCRYPTION_KEY") {
		t.Fatalf("backup: %s", out)
	}
	saved, err := filepath.Glob(filepath.Join(target, "*", "backup.info"))
	if err != nil || len(saved) != 1 {
		t.Fatal("no single backup", saved, err)
	}
	backup := filepath.Dir(saved[0])
	for _, file := range []string{"backup.info", "roles.sql"} {
		content, err := os.ReadFile(filepath.Join(backup, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range append(b.secrets, "PASSWORD ", "SCRAM-SHA-256") {
			if strings.Contains(string(content), secret) {
				t.Errorf("%s contains a password", file)
			}
		}
	}
	if out, ok := b.script("restore", backup); ok || !strings.Contains(out, "is not empty") {
		t.Fatalf("restore over an installation: %s", out)
	}

	testdb.DropInstallation(t, b.dsn)
	if own {
		b.refusePrograms("restore", backup)
		b.refuseOtherVersions(backup)
	}
	// Half of the archive, as after an interruption.
	half := copyBackup(t, backup, nil)
	if info, err := os.Stat(filepath.Join(half, "database.dump")); err != nil || os.Truncate(filepath.Join(half, "database.dump"), info.Size()/2) != nil {
		t.Fatal("shorten the archive", err)
	}
	if out, ok := b.script("restore", half); ok || !strings.Contains(out, "run the same command again") {
		t.Fatalf("restore of half an archive: %s", out)
	}
	if got := b.databases(); !slices.Equal(got, []string{b.name + "_unfinished_restore"}) {
		t.Fatalf("databases after an interrupted restore: %v", got)
	}
	if out, ok := b.script("restore", backup); !ok {
		t.Fatalf("restore: %s", out)
	}
	if got := b.databases(); !slices.Equal(got, []string{b.name}) {
		t.Fatalf("databases after the restore: %v", got)
	}

	want = slices.DeleteFunc(want, func(line string) bool { return line == "database right PUBLIC CONNECT" })
	want = append(want, "database right "+dbrole.ForDatabase(dbrole.Readonly, b.name)+" CONNECT", "database right "+b.operator+" CONNECT",
		// The setup lets every role that reads tables use their functions.
		"member "+b.operator+" "+dbrole.ForDatabase("skadia_functions", b.name)+" t f f")
	if own {
		// The setup before the start of the server adds the owner again.
		want = slices.DeleteFunc(want, func(line string) bool {
			return slices.ContainsFunc([]string{dbrole.API, dbrole.MapWork, dbrole.ML}, func(login string) bool {
				return strings.HasPrefix(line, "member ") && strings.HasSuffix(line, " "+dbrole.ForDatabase(login, b.name)+" t t f")
			})
		})
	}
	got := backupState(t, db.Pool)
	for _, difference := range []struct {
		what        string
		lines, from []string
	}{{"missing", want, got}, {"added", got, want}} {
		for _, line := range difference.lines {
			if !slices.Contains(difference.from, line) {
				t.Errorf("%s after the restore: %s", difference.what, line)
			}
		}
	}

	if own {
		// The script sets up as the owner. With own logins, Compose runs the
		// setup with their passwords before it starts the server.
		b.child("setup")
	}
	process, base := startAPIChild(t, 3*time.Minute, b.exe, b.root, accountRestartAddress(t), b.serverEnv, "-test.run=^TestBackupAndRestore$")
	client := &http.Client{Timeout: 10 * time.Second}
	for i, account := range accounts {
		var session struct {
			Token string `json:"token"`
		}
		body := accountRestartRequest(t, client, base, http.MethodPost, "/api/v1/auth/login", "",
			map[string]string{"email": account.email, "password": bestEffortsFixturePassword}, http.StatusOK)
		if json.Unmarshal(body, &session) != nil || session.Token == "" {
			t.Fatal("no session")
		}
		assertAccountRestartReads(t, client, base, session.Token, account, accounts[1-i].activity)
		assertAccountRestartHealthReads(t, client, base, session.Token, account, accounts[1-i])
	}
	process.stop(t)
	if reports, err := os.ReadFile(filepath.Join(b.root, "identity-reports")); err != nil || len(reports) > 0 {
		t.Errorf("identity reports: %s, %v", reports, err)
	}
}

// backupInstallation is an installation whose services are the test program
// and the container of the test database.
type backupInstallation struct {
	t                         *testing.T
	exe, root, dsn, name, bin string
	operator                  string // a role that is not part of Skadia
	setupEnv, serverEnv       []string
	secrets                   []string
	admin                     *pgxpool.Pool
}

func newBackupInstallation(t *testing.T, tools []string, own bool) *backupInstallation {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := filepath.Abs("../../../../config/badrouter")
	if err != nil {
		t.Fatal(err)
	}
	b := &backupInstallation{t: t, exe: exe, root: t.TempDir(), bin: t.TempDir(), dsn: testdb.EmptyDSN(t)}
	address, err := url.Parse(b.dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	b.name = strings.TrimPrefix(address.Path, "/")
	b.operator = "operator_" + b.name
	b.admin = b.open("postgres")
	t.Cleanup(func() {
		for _, sql := range []string{
			"DROP DATABASE IF EXISTS " + b.name + "_unfinished_restore WITH (FORCE)",
			"DROP DATABASE IF EXISTS " + b.name + " WITH (FORCE)",
			"DROP ROLE IF EXISTS " + b.operator,
		} {
			_, _ = b.admin.Exec(context.Background(), sql)
		}
	})
	logins := []string{"READONLY_DATABASE_URL=" + loginURL(t, b.dsn, dbrole.Readonly), "TILES_DATABASE_URL=" + loginURL(t, b.dsn, dbrole.Tiles)}
	b.serverEnv = append(accountRestartEnvironment(t, b.root, b.dsn), "BADROUTER_PROFILE_DIR="+profiles, settingChildEnv+"=1", backupChildEnv+"=server")
	if own {
		logins = append(logins, "SKADIA_ACCOUNT_MODE=strict",
			"API_DATABASE_URL="+serverLoginURL(t, b.dsn, dbrole.API), "MAPWORK_DATABASE_URL="+serverLoginURL(t, b.dsn, dbrole.MapWork))
		b.serverEnv = append(b.serverEnv, "DATABASE_URL=")
	}
	for _, login := range logins {
		_, value, _ := strings.Cut(login, "=")
		if u, err := url.Parse(value); err == nil && u.User != nil {
			password, _ := u.User.Password()
			b.secrets = append(b.secrets, password)
		}
	}
	b.serverEnv = append(b.serverEnv, logins...)
	b.setupEnv = append([]string{"DATABASE_URL=" + b.dsn, "DEV_AUTH=false", "HOME=" + b.root}, logins...)

	// Stands for the container command: the script calls it through
	// scripts/compose.sh as "docker compose exec" and "docker compose run".
	// The file "program" replaces the API image.
	command := fmt.Sprintf(`#!/bin/sh
shift
case "$1" in
version) exit 0 ;;
exec) shift 3; exec %s env POSTGRES_DB=%s "$@" ;;
run) if [ -f "${0%%/*}/program" ]; then . "${0%%/*}/program"; fi
	while [ "$1" != /api ]; do shift; done; shift; %s="$*" exec '%s' '-test.run=^TestBackupAndRestore$' ;;
esac
exit 64
`, strings.Join(tools, " "), b.name, backupChildEnv, exe)
	if err := os.WriteFile(filepath.Join(b.bin, "docker"), []byte(command), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.bin, "env"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

// open returns a pool of the owner.
func (b *backupInstallation) open(name string) *pgxpool.Pool {
	b.t.Helper()
	cfg, err := pgxpool.ParseConfig(b.dsn)
	if err != nil {
		b.t.Fatal("invalid test URL")
	}
	cfg.ConnConfig.Database = name
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	pool, err := pgxpool.NewWithConfig(b.t.Context(), cfg)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(pool.Close)
	return pool
}

func (b *backupInstallation) child(args string) {
	b.t.Helper()
	cmd := exec.CommandContext(b.t.Context(), b.exe, "-test.run=^TestBackupAndRestore$")
	cmd.Dir, cmd.Env = b.root, append(slices.Clone(b.setupEnv), backupChildEnv+"="+args)
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("api %s: %v: %s", args, err, out)
	}
}

// script runs the backup script and returns its output, which must not hold
// a password.
func (b *backupInstallation) script(args ...string) (string, bool) {
	b.t.Helper()
	path, err := filepath.Abs("../../../../scripts/backup-restore.sh")
	if err != nil {
		b.t.Fatal(err)
	}
	cmd := exec.CommandContext(b.t.Context(), path, args...)
	cmd.Dir = b.root
	cmd.Env = append(slices.Clone(b.setupEnv), "PATH="+b.bin+":"+os.Getenv("PATH"), "SKADIA_CONTAINER_RUNTIME=docker",
		"SKADIA_ENV_FILE="+filepath.Join(b.bin, "env"), "SKADIA_DATA_ROOT="+b.root)
	out, err := cmd.CombinedOutput()
	for _, secret := range b.secrets {
		if strings.Contains(string(out), secret) {
			b.t.Errorf("the output of %v contains a password", args)
		}
	}
	return string(out), err == nil
}

// databases lists the databases of this installation.
func (b *backupInstallation) databases() []string {
	b.t.Helper()
	rows, err := b.admin.Query(b.t.Context(), "SELECT datname FROM pg_database WHERE starts_with(datname, $1)", b.name)
	if err != nil {
		b.t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		b.t.Fatal(err)
	}
	return names
}

// refusePrograms shows that the script changes nothing with an API image that
// is missing, too old or belongs to another schema.
func (b *backupInstallation) refusePrograms(args ...string) {
	b.t.Helper()
	program := filepath.Join(b.bin, "program")
	for script, message := range map[string]string{
		"exit 1": "The API image does not run",
		`for last; do :; done; [ "$last" = true ]; exit`: "too old for this script",
		"echo 1 synthetic; exit 0":                       "API image has schema version 1",
	} {
		if err := os.WriteFile(program, []byte(script), 0o600); err != nil {
			b.t.Fatal(err)
		}
		if out, ok := b.script(args...); ok || !strings.Contains(out, message) {
			b.t.Errorf("%s with the program %q: %s", args[0], script, out)
		}
	}
	if err := os.Remove(program); err != nil {
		b.t.Fatal(err)
	}
}

// refuseOtherVersions shows that a backup which needs something else than
// this installation has changes nothing and names what it needs.
func (b *backupInstallation) refuseOtherVersions(backup string) {
	b.t.Run("other versions", func(t *testing.T) {
		for _, wrong := range []struct{ line, value, message string }{
			{"schema=.*", "schema=1", "needs a program with schema version 1. Check out a commit whose newest migration"},
			{`program=.*((?s:.*))schema=.*`, "program=synthetic${1}schema=1", "Check out commit synthetic,"},
			{"postgres=.*", "postgres=1", "needs PostgreSQL 1,"},
			{"extension=timescaledb .*", "extension=timescaledb 0.0.1 public", "needs version 0.0.1 of the extension timescaledb,"},
			{"owner=.*", "owner=synthetic_owner", "belongs to the login synthetic_owner,"},
			{"database=.*", "database=synthetic_name", "from the database synthetic_name,"},
			{"owner=.*", "$0\nrole=synthetic_missing", "the role synthetic_missing,"},
		} {
			t.Run(wrong.value, func(t *testing.T) {
				t.Parallel()
				changed := copyBackup(t, backup, func(info string) string {
					return regexp.MustCompile("(?m)^"+wrong.line+"$").ReplaceAllString(info, wrong.value)
				})
				if out, ok := b.script("restore", changed); ok || !regexp.MustCompile(wrong.message).MatchString(out) {
					t.Errorf("restore: %s", out)
				}
			})
		}
	})
}

func copyBackup(t *testing.T, backup string, change func(string) string) string {
	t.Helper()
	target := t.TempDir()
	if err := os.CopyFS(target, os.DirFS(backup)); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		path := filepath.Join(target, "backup.info")
		info, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(change(string(info))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return target
}

// backupState lists what a restore has to bring back: the roles, the rights
// on the database and its relations, the compressed chunks and the rows of
// every table. The records of the access rules change with every setup.
// The archive lists the roles of a policy in any order.
func backupState(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	collect := func(sql string) []string {
		t.Helper()
		rows, err := pool.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	state := collect(`WITH own AS (SELECT * FROM pg_roles WHERE shobj_description(oid, 'pg_authid') = 'Skadia database role for ' || current_database())
		SELECT concat_ws(' ', 'role', rolname, rolcanlogin, rolinherit, rolsuper, rolbypassrls, rolcreaterole, rolcreatedb, rolconfig::text) FROM own
		UNION ALL SELECT concat_ws(' ', 'member', m.member::regrole, m.roleid::regrole, inherit_option, set_option, admin_option)
			FROM pg_auth_members m WHERE m.member IN (SELECT oid FROM own) OR m.roleid IN (SELECT oid FROM own)
		UNION ALL SELECT concat_ws(' ', 'database right', CASE grantee WHEN 0 THEN 'PUBLIC' ELSE pg_get_userbyid(grantee) END, privilege_type)
			FROM pg_database, aclexplode(datacl) WHERE datname = current_database()
		UNION ALL SELECT concat_ws(' ', 'relation', c.oid::regclass, relowner::regrole, relrowsecurity, (SELECT string_agg(concat_ws(':', grantee::regrole, privilege_type), ',' ORDER BY grantee::regrole::text, privilege_type)
				FROM aclexplode(coalesce(relacl, acldefault(CASE relkind WHEN 'S' THEN 's' ELSE 'r' END::"char", relowner)))))
			FROM pg_class c WHERE relkind IN ('r', 'p', 'v', 'm', 'S') AND relnamespace::regnamespace::text IN ('public', 'dem', 'skadia_account', 'skadia_rules', 'skadia_task')
		UNION ALL SELECT 'policy ' || polrelid::regclass || ' ' || polname || ' ' || md5(concat_ws(' ', ARRAY(SELECT role::regrole::text FROM unnest(polroles) role ORDER BY 1), pg_get_expr(polqual, polrelid), pg_get_expr(polwithcheck, polrelid))) FROM pg_policy
		UNION ALL SELECT 'extension ' || extname || ' ' || extversion FROM pg_extension
		UNION ALL SELECT 'compressed chunks ' || count(*) FROM timescaledb_information.chunks WHERE is_compressed`)
	digests := collect(`SELECT format('SELECT %L || count(*) || '' '' || md5(coalesce(string_agg(md5(x::text), '''' ORDER BY md5(x::text)), '''')) FROM %s x', 'rows of ' || c.oid::regclass || ' ', c.oid::regclass)
		FROM pg_class c WHERE relkind IN ('r', 'p') AND NOT relispartition AND relnamespace::regnamespace::text IN ('public', 'dem')`)
	return append(state, collect(strings.Join(digests, " UNION ALL "))...)
}
