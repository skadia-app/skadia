package migrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// savepointDB lets the runner work inside one outer transaction: each
// transaction of the runner becomes a savepoint, and the test rolls back all
// of it in the end.
type savepointDB struct{ pgx.Tx }

func (db savepointDB) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return db.Begin(ctx)
}

// The request account rules need their tables exclusively and wait for each
// less than a second. While another session uses one of the tables, an
// attempt gives up and the runner starts again: the migration goes through
// once the table is free, and changes nothing when it never is.
func TestRequestAccountScopeGivesUpWaitingForATable(t *testing.T) {
	ctx := t.Context()
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var m embeddedMigration
	for _, candidate := range migrations {
		if strings.HasSuffix(candidate.name, "_request_account_scope.up.sql") {
			m = candidate
		}
	}
	if m.name == "" {
		t.Fatal("no migration for the request account rules")
	}
	// Only the upgrades are embedded; the rollback is read from the source tree.
	read := func(name string) string {
		t.Helper()
		sql, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(sql)
	}
	up, down := read(m.name), read(strings.TrimSuffix(m.name, ".up.sql")+".down.sql")
	const wait = "SET LOCAL lock_timeout = '500ms';"
	if strings.Count(up, wait) != 1 {
		t.Fatalf("the migration must limit its lock waits with %q", wait)
	}

	for _, released := range []bool{true, false} {
		name := "table stays in use"
		if released {
			name = "table becomes free"
		}
		t.Run(name, func(t *testing.T) {
			pool, schema := privateSchemaPool(t, 4)
			if _, err := pool.Exec(ctx, "CREATE SEQUENCE attempts"); err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			// The state before the migration, with its version not yet recorded.
			if _, err := tx.Exec(ctx, down); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, dirty) VALUES ($1, false)", m.version-1); err != nil {
				t.Fatal(err)
			}

			// A table of a later migration keeps the rule it was created with.
			var laterRules int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM pg_policy WHERE polname = 'request_account_scope'").Scan(&laterRules); err != nil {
				t.Fatal(err)
			}

			// Another session reads a table the migration needs, as a backup
			// or a long query would. The rollback above does not touch it.
			reader, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Rollback(context.WithoutCancel(ctx))
			if _, err := reader.Exec(ctx, "LOCK TABLE public.notifications IN ACCESS SHARE MODE"); err != nil {
				t.Fatal(err)
			}
			freed := make(chan error, 1)
			if released {
				// The sequence counts the attempts and keeps its value when
				// one is rolled back. Free the table once the second began.
				go func() {
					for {
						var attempts int64
						if err := pool.QueryRow(ctx, "SELECT last_value FROM attempts").Scan(&attempts); err != nil {
							freed <- err
							return
						}
						if attempts >= 2 {
							freed <- reader.Rollback(ctx)
							return
						}
						time.Sleep(5 * time.Millisecond)
					}
				}()
			}

			statement := up
			if !released {
				// No attempt can succeed here, so a shorter wait shows the
				// same. The other case runs the migration as shipped.
				statement = strings.Replace(up, wait, "SET LOCAL lock_timeout = '100ms';", 1)
			}
			err = applyMigration(ctx, savepointDB{tx}, m, fmt.Sprintf("SELECT nextval('%s.attempts');\n", schema)+statement)

			var attempts, version int64
			var rules int
			var checkInstalled bool
			if scanErr := tx.QueryRow(ctx, `
				SELECT (SELECT last_value FROM attempts), (SELECT max(version) FROM schema_migrations),
				       (SELECT count(*) FROM pg_policy WHERE polname = 'request_account_scope'),
				       to_regprocedure('public.skadia_request_rule_gaps()') IS NOT NULL`,
			).Scan(&attempts, &version, &rules, &checkInstalled); scanErr != nil {
				t.Fatalf("read the state after the run (%v): %v", err, scanErr)
			}
			if released {
				if err != nil || attempts < 2 || version != m.version || rules <= laterRules || !checkInstalled {
					t.Fatalf("run = %v after %d attempts, version %d, %d rules, check installed %v; want success after a repeated attempt",
						err, attempts, version, rules, checkInstalled)
				}
				if freeErr := <-freed; freeErr != nil {
					t.Fatalf("free the table: %v", freeErr)
				}
				return
			}
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != lockNotAvailable ||
				!strings.Contains(err.Error(), "start again when that session has finished") {
				t.Fatalf("run = %v, want the lock wait that ran out and the advice to start again", err)
			}
			if attempts != deadlockAttempts || version != m.version-1 || rules != laterRules || checkInstalled {
				t.Fatalf("%d attempts, version %d, %d rules, check installed %v; want %d attempts and still %d rules",
					attempts, version, rules, checkInstalled, deadlockAttempts, laterRules)
			}
			if current, err := ReadSchemaVersion(ctx, tx); err != nil || current != m.version-1 {
				t.Fatalf("ReadSchemaVersion = %d, %v; want the clean version %d", current, err, m.version-1)
			}
		})
	}
}
