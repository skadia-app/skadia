package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The profile view has a row only for a request bound to an activity. A
// reader without that binding finds no profile; a statement that fails is an
// error and never a missing profile.
func TestZoneProfileMaxHR_MissingProfile(t *testing.T) {
	tx, err := testdb.Open(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback: %v", err)
		}
	})
	if maxHR, found, err := getZoneProfileMaxHR(t.Context(), tx); err != nil || found || maxHR != 0 {
		t.Fatalf("unbound reader: max HR %d, found %v, error %v; want no profile", maxHR, found, err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT 1 / 0"); err == nil {
		t.Fatal("the failing statement succeeded")
	}
	if _, found, err := getZoneProfileMaxHR(t.Context(), tx); err == nil || found {
		t.Fatalf("failed transaction: found %v, error %v; want an error", found, err)
	}
}
