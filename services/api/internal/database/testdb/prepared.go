package testdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// sessionWait is how long the server may take to end the sessions of a copy
// after the test closed them.
const sessionWait = 10 * time.Second

// Prepared is a database that many tests of a package need in the same
// starting state, usually an empty installation with all migrations. The
// state is built once, and every test gets a fresh copy of it.
//
// All copies have the same name, one after another: the roles of an
// installation are named after its database, and its grants and policies
// refer to these roles. The roles belong to the server and are shared by the
// copies, so a test that changes them fails. Such a test needs EmptyDSN.
type Prepared struct {
	prepare     func(context.Context, *pgxpool.Pool) error
	number      int32
	sessionWait time.Duration

	once sync.Once
	// err is why no test can get a copy any more.
	err error
	// admin is a pool of the surrounding test database.
	admin *pgxpool.Pool
	// name is the database the tests use, source the one it is copied from.
	name, source, dsn string
	access            []string
	roles             []string

	mu    sync.Mutex
	inUse bool
}

var preparedCount atomic.Int32

// NewPrepared describes the starting state. Nothing happens before the first
// test asks for it. Keep the result in a package variable.
func NewPrepared(prepare func(context.Context, *pgxpool.Pool) error) *Prepared {
	return &Prepared{prepare: prepare, number: preparedCount.Add(1), sessionWait: sessionWait}
}

// Run runs the tests of the package and removes the databases afterwards.
// Call it from TestMain. What a crashed run leaves behind is removed by the
// next run of the package with the same test database. Two such runs at the
// same time would therefore disturb each other; test_db.sh run prevents that.
// A package with several databases names the others as more.
func (p *Prepared) Run(m *testing.M, more ...*Prepared) int {
	code := m.Run()
	for _, p := range append(more, p) {
		if p.admin == nil {
			continue
		}
		if err := p.remove(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "testdb.Prepared:", err)
			code = max(code, 1)
		}
	}
	return code
}

// DSN returns the address of a fresh copy for this test. Only one test at a
// time can have one, so tests that use it cannot run in parallel. Close pools
// in a t.Cleanup registered after this call: the test fails if it leaves a
// session open.
func (p *Prepared) DSN(t testing.TB) string {
	t.Helper()
	base := RequireSafeDSN(t)
	if err := p.acquire(); err != nil {
		t.Fatalf("testdb.Prepared: %v", err)
	}
	t.Cleanup(p.release)
	admin := Open(t)
	p.once.Do(func() { p.err = p.build(context.Background(), admin, base) })
	if p.err != nil {
		t.Fatalf("testdb.Prepared: %v", p.err)
	}
	t.Cleanup(func() {
		if err := p.finish(context.Background(), t.Name()); err != nil {
			t.Errorf("testdb.Prepared: %v", err)
		}
	})
	if err := p.copy(t.Context()); err != nil {
		t.Fatalf("testdb.Prepared: %v", err)
	}
	return p.dsn
}

func (p *Prepared) acquire() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inUse {
		return errors.New("the database is already in use, by this or another test")
	}
	p.inUse = true
	return nil
}

func (p *Prepared) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inUse = false
}

// build creates the starting state under the name the tests use, so that its
// roles fit, and then sets the database aside as the source of the copies.
func (p *Prepared) build(ctx context.Context, admin *pgxpool.Pool, base string) error {
	p.admin = admin
	// The names are the same in every run, so that a run finds what a crashed
	// one left behind. Tests of a package run in its directory.
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	var parts [2]string
	for i, kind := range []string{"copy", "source"} {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%d\n%s", admin.Config().ConnConfig.Database, dir, p.number, kind))
		parts[i] = "skadia_test_" + hex.EncodeToString(sum[:6])
	}
	p.name, p.source = parts[0], parts[1]
	if err := p.remove(ctx); err != nil {
		return fmt.Errorf("remove the databases of an earlier run: %w", err)
	}
	if p.dsn, err = createDatabase(ctx, admin, base, p.name); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, p.dsn)
	if err != nil {
		return err
	}
	err = p.prepare(ctx, pool)
	pool.Close()
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	// A copy needs a source without sessions. Background workers of the
	// database count as well and would come back while it takes connections.
	if err := p.exec(ctx,
		"ALTER DATABASE "+p.name+" WITH ALLOW_CONNECTIONS false",
		"SELECT pg_terminate_backend(pid, 10000) FROM pg_stat_activity WHERE datname = '"+p.name+"'",
		"ALTER DATABASE "+p.name+" RENAME TO "+p.source,
	); err != nil {
		return fmt.Errorf("set the source aside: %w", err)
	}
	if p.access, err = p.readAccess(ctx); err != nil {
		return err
	}
	p.roles, err = p.roleState(ctx)
	return err
}

// readAccess returns the statements that give a copy the access rules of the
// source. They belong to the server, so a copy starts without them.
func (p *Prepared) readAccess(ctx context.Context) ([]string, error) {
	var settings int
	if err := p.admin.QueryRow(ctx, `SELECT count(*) FROM pg_db_role_setting s
		JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = $1`, p.source).Scan(&settings); err != nil {
		return nil, fmt.Errorf("read database settings: %w", err)
	}
	if settings > 0 {
		return nil, errors.New("the database has settings of its own (ALTER DATABASE ... SET), which its copies would lose; apply them in readAccess")
	}
	return p.list(ctx, "database grants", `
		SELECT format('REVOKE ALL ON DATABASE %I FROM PUBLIC', $2::text)
		FROM pg_database WHERE datname = $1 AND datacl IS NOT NULL
		UNION ALL
		SELECT format('GRANT %s ON DATABASE %I TO %s%s', a.privilege_type, $2::text,
			CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(a.grantee)) END,
			CASE WHEN a.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END)
		FROM pg_database d, aclexplode(d.datacl) a WHERE d.datname = $1`, p.source, p.name)
}

// roleState describes the roles of the installation with their attributes,
// settings, memberships and a digest of their passwords.
func (p *Prepared) roleState(ctx context.Context) ([]string, error) {
	return p.list(ctx, "roles", `
		WITH own AS (SELECT r.* FROM pg_roles r
			WHERE shobj_description(r.oid, 'pg_authid') = 'Skadia database role for ' || $1)
		SELECT own::text || ' ' || COALESCE(md5(a.rolpassword), '') FROM own JOIN pg_authid a USING (oid)
		UNION ALL
		SELECT format('%s in %s by %s: %s %s %s', m.member::regrole, m.roleid::regrole, m.grantor::regrole,
			m.admin_option, m.inherit_option, m.set_option)
		FROM pg_auth_members m WHERE m.member IN (SELECT oid FROM own) OR m.roleid IN (SELECT oid FROM own)
		ORDER BY 1`, p.name)
}

// copy creates the database of the next test.
func (p *Prepared) copy(ctx context.Context) error {
	if err := p.exec(ctx, append([]string{"CREATE DATABASE " + p.name + " TEMPLATE " + p.source}, p.access...)...); err != nil {
		return fmt.Errorf("copy the database: %w", err)
	}
	return nil
}

// finish drops the copy of the named test and reports what the test would
// pass on to the next one.
func (p *Prepared) finish(ctx context.Context, test string) error {
	// A session that is still open belongs to a pool that would connect to
	// the next copy, which has the same address.
	var errs []error
	for deadline := time.Now().Add(p.sessionWait); ; time.Sleep(5 * time.Millisecond) {
		var sessions int
		if err := p.admin.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = $1 AND backend_type = 'client backend'`, p.name).Scan(&sessions); err != nil {
			errs = append(errs, fmt.Errorf("count sessions: %w", err))
			break
		}
		if sessions == 0 {
			break
		}
		if time.Now().After(deadline) {
			errs = append(errs, fmt.Errorf("%d sessions are still open after the test", sessions))
			break
		}
	}
	if err := p.exec(ctx, "DROP DATABASE IF EXISTS "+p.name+" WITH (FORCE)"); err != nil {
		errs = append(errs, err)
	}
	roles, err := p.roleState(ctx)
	if err != nil {
		errs = append(errs, err)
	} else if !slices.Equal(roles, p.roles) {
		p.err = fmt.Errorf("%s changed the roles that all tests share, it needs EmptyDSN", test)
		errs = append(errs, fmt.Errorf("%w\nbefore:\n%s\nafter:\n%s", p.err, strings.Join(p.roles, "\n"), strings.Join(roles, "\n")))
	}
	return errors.Join(errs...)
}

// remove drops both databases and the roles they share, whichever of them
// exist. The roles can only go once no database refers to them.
func (p *Prepared) remove(ctx context.Context) error {
	existing, err := p.list(ctx, "databases", `SELECT datname::text FROM pg_database WHERE datname IN ($1, $2)`, p.name, p.source)
	if err != nil {
		return err
	}
	switch {
	case slices.Contains(existing, p.source):
		err = p.exec(ctx,
			"DROP DATABASE IF EXISTS "+p.name+" WITH (FORCE)",
			"ALTER DATABASE "+p.source+" RENAME TO "+p.name)
	case !slices.Contains(existing, p.name):
		// Only roles can be left. They are found through their database.
		err = p.exec(ctx, "CREATE DATABASE "+p.name)
	}
	if err != nil {
		return err
	}
	return dropDatabase(ctx, p.admin, p.name)
}

func (p *Prepared) exec(ctx context.Context, statements ...string) error {
	for _, sql := range statements {
		if _, err := p.admin.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
	}
	return nil
}

func (p *Prepared) list(ctx context.Context, what, sql string, args ...any) ([]string, error) {
	rows, err := p.admin.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", what, err)
	}
	return values, nil
}
