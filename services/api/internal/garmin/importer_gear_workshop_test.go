package garmin

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// An account kept in the workshop receives imported gear, including its
// retirement, as workshop entries from the import.
func TestGearImporterAfterWorkshopTakeover(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	owner := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users(id,username,email,email_verified,registration_source)
 VALUES($1,$2,$3,true,'test')`, owner, "garmintest_"+owner[:8], "garmintest_"+owner[:8]+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })
	if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `[{"gearDTOS":[{"uuid":"a1","customMakeModel":"Gravel","gearTypeName":"Bike","gearStatusName":"active"},
 {"uuid":"a2","customMakeModel":"Trainer","gearTypeName":"Shoes","gearStatusName":"retired"},
 {"uuid":"a4","customMakeModel":"Glide","gearTypeName":"Skis","dateBegin":"2023-03-01T00:00:00.0"},
 {"uuid":"a5","customMakeModel":"Smash","gearTypeName":"Racket","dateBegin":"soon"}]}]`
	if err := os.WriteFile(filepath.Join(path, "someone_gear.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: NewDirSource(dir), UserID: owner, DB: db})
	if err != nil || len(result.Errors) > 0 || result.Imported != 4 {
		t.Fatalf("import after takeover: %+v %v", result, err)
	}
	if want := []importutil.ReviewNote{
		{Reason: importutil.ReviewGearType, Count: 1, Names: []string{"Smash: Racket"}},
		{Reason: importutil.ReviewPurchaseDate, Count: 1, Names: []string{"Smash: soon"}},
	}; !reflect.DeepEqual(result.Review, want) {
		t.Fatalf("to check: %+v", result.Review)
	}
	var skiType, skiBought string
	if err := db.Pool.QueryRow(ctx, `SELECT type, purchased_at::date::text FROM gear WHERE user_id=$1 AND name='Glide'`, owner).Scan(&skiType, &skiBought); err != nil || skiType != "ski" || skiBought != "2023-03-01" {
		t.Fatalf("ski: %q bought %q %v", skiType, skiBought, err)
	}
	var retired, linked, entries int
	if err := db.Pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM gear WHERE user_id=$1 AND status='retired'),
 (SELECT count(*) FROM gear WHERE user_id=$1 AND garmin_gear_id IS NOT NULL),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND source='import')`, owner).Scan(&retired, &linked, &entries); err != nil {
		t.Fatal(err)
	}
	if retired != 1 || linked != 4 || entries != 5 {
		t.Fatalf("retired=%d linked=%d import entries=%d", retired, linked, entries)
	}

	// Every file and section counts, and an unreadable file is an error.
	for name, body := range map[string]string{
		"other_gear.json":  `[{"gearDTOS":[]},{"gearDTOS":[{"uuid":"a3","customMakeModel":"Gravel","gearTypeName":"Bike"}]}]`,
		"broken_gear.json": `{`,
	} {
		if err := os.WriteFile(filepath.Join(path, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	registry := NewRegistry()
	registry.Register(&GearImporter{})
	if found := registry.Detect(NewDirSource(dir)); !found[0].Available || found[0].ItemCount != 5 {
		t.Fatalf("found: %+v", found)
	}
	report, err := registry.RunModules(ctx, nil, ImportParams{Source: NewDirSource(dir), UserID: owner, DB: db})
	want := importutil.KindResult{Kind: "gear", Created: 1, Skipped: 4, Failed: 1,
		Failures: []importutil.ReviewNote{{Reason: importutil.FailedFileUnreadable, Count: 1, Names: []string{"DI_CONNECT/DI-Connect-Fitness/broken_gear.json"}}}}
	if err != nil || len(report.Kinds) != 1 || !reflect.DeepEqual(report.Kinds[0], want) || report.Failed() {
		t.Fatalf("report: %+v %v", report, err)
	}
}
