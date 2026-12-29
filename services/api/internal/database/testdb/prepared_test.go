package testdb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// prepareSample stands in for the migrations: a role named after the
// database, which may connect and sees the rows a policy allows.
func prepareSample(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `DO $$
DECLARE reader text := 'skadia_reader_' || current_database();
BEGIN
    EXECUTE format('CREATE ROLE %I NOLOGIN', reader);
    EXECUTE format('COMMENT ON ROLE %I IS %L', reader, 'Skadia database role for ' || current_database());
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), reader);
    CREATE TABLE item (id int PRIMARY KEY);
    INSERT INTO item VALUES (1), (2);
    ALTER TABLE item ENABLE ROW LEVEL SECURITY;
    EXECUTE format('GRANT SELECT ON item TO %I', reader);
    EXECUTE format('CREATE POLICY first_only ON item TO %I USING (id = 1)', reader);
END $$`)
	return err
}

// observedTest stands in for a test whose failures are expected.
type observedTest struct {
	testing.TB
	name     string
	cleanups []func()
	failures []string
}

func (o *observedTest) Name() string     { return o.name }
func (o *observedTest) Cleanup(f func()) { o.cleanups = append(o.cleanups, f) }
func (o *observedTest) Errorf(format string, args ...any) {
	o.failures = append(o.failures, fmt.Sprintf(format, args...))
}

// Fatalf ends the test like the original. use recovers from it.
func (o *observedTest) Fatalf(format string, args ...any) {
	o.Errorf(format, args...)
	panic(o)
}

// use runs a test with a copy of p and returns its failures.
func use(t *testing.T, p *Prepared, name string, run func(dsn string)) string {
	t.Helper()
	o := &observedTest{TB: t, name: name}
	func() {
		defer func() {
			if r := recover(); r != nil && r != any(o) {
				panic(r)
			}
		}()
		run(p.DSN(o))
	}()
	for _, cleanup := range slices.Backward(o.cleanups) {
		cleanup()
	}
	return strings.Join(o.failures, "\n")
}

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// removePrepared requires that neither a database nor a role is left.
func removePrepared(t *testing.T, p *Prepared) {
	t.Helper()
	if err := p.remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := p.admin.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM pg_database WHERE datname IN ($1, $2))
		+ (SELECT count(*) FROM pg_roles WHERE rolname = 'skadia_reader_' || $1)`, p.name, p.source).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d databases or roles are left: %v", left, err)
	}
}

func TestPreparedCopies(t *testing.T) {
	Open(t)
	p := NewPrepared(prepareSample)
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			conn := connect(t, p.DSN(t))
			reader := pgx.Identifier{"skadia_reader_" + p.name}.Sanitize()
			var rows int
			var public, allowed bool
			if err := conn.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM item),
				EXISTS (SELECT FROM aclexplode(d.datacl) WHERE grantee = 0 AND privilege_type = 'CONNECT'),
				EXISTS (SELECT FROM aclexplode(d.datacl) WHERE grantee = $1::regrole AND privilege_type = 'CONNECT')
				FROM pg_database d WHERE datname = current_database()`, reader).Scan(&rows, &public, &allowed); err != nil {
				t.Fatal(err)
			}
			if rows != 2 || public || !allowed {
				t.Errorf("rows %d, public may connect %t, reader may connect %t", rows, public, allowed)
			}
			if _, err := conn.Exec(t.Context(), "SET ROLE "+reader); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM item").Scan(&rows); err != nil || rows != 1 {
				t.Errorf("the policy shows %d rows: %v", rows, err)
			}
			// The next copy must not see any of this.
			if _, err := conn.Exec(t.Context(), "RESET ROLE; DROP POLICY first_only ON item; TRUNCATE item"); err != nil {
				t.Fatal(err)
			}
			if got := use(t, p, "parallel", func(string) {}); !strings.Contains(got, "already in use") {
				t.Errorf("a second test got the database that is in use: %q", got)
			}
			// The refused test must not have released the database.
			if !p.inUse {
				t.Error("the database counts as free while the test uses it")
			}
		})
	}
	removePrepared(t, p)
}

func TestPreparedReportsOpenSessions(t *testing.T) {
	Open(t)
	p := NewPrepared(prepareSample)
	p.sessionWait = 0
	if got := use(t, p, "leaking", func(dsn string) { connect(t, dsn) }); !strings.Contains(got, "1 sessions are still open") {
		t.Errorf("failures: %q", got)
	}
	removePrepared(t, p)
}

func TestPreparedReportsChangedRoles(t *testing.T) {
	Open(t)
	for _, change := range []string{
		"ALTER ROLE %s CONNECTION LIMIT 1", "ALTER ROLE %s SET work_mem = '1MB'", "GRANT pg_monitor TO %s",
		"ALTER ROLE %s PASSWORD 'other'",
	} {
		p := NewPrepared(prepareSample)
		got := use(t, p, "culprit", func(string) {
			if err := p.exec(t.Context(), fmt.Sprintf(change, "skadia_reader_"+p.name)); err != nil {
				t.Fatal(err)
			}
		})
		if !strings.Contains(got, "culprit changed the roles") {
			t.Errorf("%s: %q", change, got)
		}
		if got := use(t, p, "next", func(string) { t.Error("got a copy with changed roles") }); !strings.Contains(got, "culprit changed the roles") {
			t.Errorf("the next test does not name the cause: %q", got)
		}
		removePrepared(t, p)
	}
}

func TestPreparedFailedPreparation(t *testing.T) {
	Open(t)
	for want, fail := range map[string]func(context.Context, *pgxpool.Pool) error{
		"no table": func(context.Context, *pgxpool.Pool) error { return errors.New("no table") },
		// The copies would silently lose settings of the database.
		"settings of its own": func(ctx context.Context, pool *pgxpool.Pool) error {
			_, err := pool.Exec(ctx, `DO $$ BEGIN
				EXECUTE format('ALTER DATABASE %I SET work_mem = ''1MB''', current_database()); END $$`)
			return err
		},
	} {
		p := NewPrepared(func(ctx context.Context, pool *pgxpool.Pool) error {
			if err := prepareSample(ctx, pool); err != nil {
				return err
			}
			return fail(ctx, pool)
		})
		for _, name := range []string{"first", "second"} {
			if got := use(t, p, name, func(string) { t.Error("got a copy") }); !strings.Contains(got, want) {
				t.Errorf("%s test: got %q, want %q", name, got, want)
			}
		}
		removePrepared(t, p)
	}
}

// A crashed run leaves its databases or, if it died while removing them, only
// the roles.
func TestPreparedReplacesLeftovers(t *testing.T) {
	Open(t)
	for _, state := range []string{"source and copy", "source", "copy", "roles"} {
		crashed := NewPrepared(prepareSample)
		if err := crashed.build(t.Context(), Open(t), RequireSafeDSN(t)); err != nil {
			t.Fatal(err)
		}
		var err error
		switch state {
		case "source and copy":
			err = crashed.copy(t.Context())
		case "copy":
			err = crashed.exec(t.Context(), "ALTER DATABASE "+crashed.source+" RENAME TO "+crashed.name)
		case "roles":
			err = crashed.exec(t.Context(), "DROP DATABASE "+crashed.source)
		}
		if err != nil {
			t.Fatal(err)
		}
		next := NewPrepared(prepareSample)
		next.number = crashed.number
		if got := use(t, next, "next run", func(string) {}); got != "" {
			t.Errorf("%s left: %s", state, got)
		}
		removePrepared(t, next)
	}
}
