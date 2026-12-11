package geodata

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// versionTestTx returns a transaction that is rolled back when the test ends.
func versionTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestVersion_BumpReadAndAdopted(t *testing.T) {
	tx := versionTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key IN ($1, $2)`, VersionKey, AdoptedKey); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadVersion(ctx, tx); err != nil || v != 0 {
		t.Fatalf("ReadVersion unset = %d, %v", v, err)
	}
	for want := int64(1); want <= 3; want++ {
		v, err := BumpVersion(ctx, tx)
		if err != nil || v != want {
			t.Fatalf("BumpVersion = %d, %v; want %d", v, err, want)
		}
	}
	if v, err := ReadVersion(ctx, tx); err != nil || v != 3 {
		t.Fatalf("ReadVersion = %d, %v", v, err)
	}
	if _, ok, err := ReadAdopted(ctx, tx); err != nil || ok {
		t.Fatalf("ReadAdopted unset = %v, %v", ok, err)
	}
	if err := MarkAdopted(ctx, tx, "1"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := ReadAdopted(ctx, tx); err != nil || !ok || v != "1" {
		t.Fatalf("ReadAdopted = %q, %v, %v", v, ok, err)
	}
}
