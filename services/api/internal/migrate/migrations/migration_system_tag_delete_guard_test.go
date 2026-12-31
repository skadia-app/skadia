package migrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Until the installation step has created the account directory, the guard
// of system tags asks the accounts table: a system tag is refused, and the
// system tags of an account go with the account. The tests of this package
// run in such a database.
func TestMigration_SystemTagDeleteGuard_WithoutAccountDirectory(t *testing.T) {
	ctx, tx := beginMigrationTx(t)
	var directory *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.skadia_accounts')::text`).Scan(&directory); err != nil || directory != nil {
		t.Fatalf("this test needs a database without the account directory: %v", err)
	}
	f := makeDirectionAFixture(t, ctx, tx)
	if _, err := tx.Exec(ctx, `SAVEPOINT refused`); err != nil {
		t.Fatal(err)
	}
	_, err := tx.Exec(ctx, `DELETE FROM tags WHERE id = $1`, f.indoorTagID)
	if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "P0001" || !strings.HasPrefix(pg.Message, "System-Tags") {
		t.Fatalf("a system tag was deleted or the guard failed differently: %v", err)
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT refused`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, f.userID); err != nil {
		t.Fatalf("delete the account: %v", err)
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tags WHERE user_id = $1`, f.userID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the deleted account kept %d tags: %v", left, err)
	}
}
