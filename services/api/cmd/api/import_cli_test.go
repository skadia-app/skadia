package main

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
)

// The command line import has no job row. While it runs, the automatic
// workshop takeover waits for it like for an import job.
func TestImportCLIDefersWorkshopTakeover(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,email_verified,registration_source,is_active) VALUES($1,$2,$3,true,'test',true)`, id, "imp_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
	failed := errors.New("import failed")
	_, err := runMarkedImport(t.Context(), db, id, func() (*dataimport.ImportResult, error) {
		result, err := db.RunWorkshopTakeover(t.Context(), id, database.WorkshopTakeoverOptions{})
		if err != nil || result.Skipped != database.WorkshopTakeoverDeferred {
			t.Errorf("takeover during the import %+v: %v", result, err)
		}
		return nil, failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("import: %v", err)
	}
	// The mark ends with the import, also a failed one.
	result, err := db.RunWorkshopTakeover(t.Context(), id, database.WorkshopTakeoverOptions{})
	if err != nil || result.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover after the import %+v: %v", result, err)
	}
}
