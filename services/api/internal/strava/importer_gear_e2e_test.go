package strava

import (
	"context"
	"fmt"
	"io/fs"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// memorySource is a minimal ExportSource that serves pre-loaded CSV rows.
type memorySource struct {
	files map[string][][]string
}

func (m memorySource) BaseDir() string { return "" }

func (m memorySource) FindFiles(_ string) ([]string, error) { return nil, nil }

func (m memorySource) Exists(name string) bool {
	_, ok := m.files[name]
	return ok
}

func (m memorySource) ReadCSV(name string) ([][]string, error) {
	rows, ok := m.files[name]
	if !ok {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	if rows == nil {
		return nil, fmt.Errorf("parse csv %s", name)
	}
	return rows, nil
}

func (m memorySource) ReadFile(_ string) ([]byte, error) {
	return nil, fmt.Errorf("ReadFile not implemented for memorySource")
}

// insertStravaTestUser inserts a minimal user row and registers cleanup.
func insertStravaTestUser(t *testing.T, db *database.DB) string {
	t.Helper()
	ctx := context.Background()
	uid := uuid.New().String()
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		uid,
		"stravatest_"+uid[:8],
		"stravatest_"+uid[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insertStravaTestUser: %v", err)
	}
	t.Cleanup(func() {
		db.Pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", uid) //nolint:errcheck
	})
	testdb.CleanupUserJobs(t, db.Pool, uid)
	return uid
}

func TestGearImporterE2E_ImportsBikeAndComponent(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertStravaTestUser(t, db)

	// bikes.csv: Fahrradname, Fahrradmarke, Fahrradmodell, Fahrrad-Standardsportarten
	bikes := [][]string{
		{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"},
		{"Testbike", "Brand", "Model", "E-Mountain Bike Ride"},
	}

	// components.csv: Fahrradname, Komponentenart, Komponentenmarke, Komponentenmodell
	components := [][]string{
		{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"},
		{"Testbike", "Kette", "KetteBrand", "KetteModel"},
		{"Testbike", "Federgabel", "ForkBrand", "ForkModel"},
		{"Testbike", "Bremsbeläge", "BrakeBrand", "BrakeModel"},
		{"Testbike", "Zahnkranzpaket", "CassetteBrand", "CassetteModel"},
	}

	src := memorySource{files: map[string][][]string{
		"bikes.csv":      bikes,
		"components.csv": components,
	}}

	imp := &GearImporter{}
	result, err := imp.Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
	})
	if err != nil {
		t.Fatalf("Import returned error: %v", err)
	}
	if result.Imported < 5 {
		t.Fatalf("Imported = %d, want >= 5 (1 bike + 4 components); errors: %v", result.Imported, result.Errors)
	}

	// Verify the bike was stored with the correct display name.
	// buildGearName("Testbike", "Brand", "Model") → "Testbike" (name takes priority).
	gears, err := db.ListGear(ctx, userID, "")
	if err != nil {
		t.Fatalf("ListGear: %v", err)
	}
	if len(gears) != 1 {
		t.Fatalf("ListGear returned %d items, want 1", len(gears))
	}
	if gears[0].Name != "Testbike" {
		t.Fatalf("gear.Name = %q, want %q", gears[0].Name, "Testbike")
	}
	if gears[0].Type != "bike" {
		t.Fatalf("gear.Type = %q, want %q", gears[0].Type, "bike")
	}
	if got, ok := gears[0].Modifiers["is_electric"].(bool); !ok || !got {
		t.Fatalf("gear.Modifiers[is_electric] = %#v, want true", gears[0].Modifiers["is_electric"])
	}

	// Verify components were attached and mapped to schema component keys.
	gear, err := db.GetGear(ctx, gears[0].ID)
	if err != nil {
		t.Fatalf("GetGear: %v", err)
	}
	if len(gear.Components) != 4 {
		t.Fatalf("gear.Components len = %d, want 4", len(gear.Components))
	}
	componentTypes := map[string]string{}
	for _, component := range gear.Components {
		componentTypes[component.Name] = component.Type
	}
	wantTypes := map[string]string{
		"Kette KetteModel":             "bike.chain",
		"Federgabel ForkModel":         "bike.fork",
		"Bremsbeläge BrakeModel":       "bike.brake_pads",
		"Zahnkranzpaket CassetteModel": "bike.cassette",
	}
	for name, want := range wantTypes {
		if componentTypes[name] != want {
			t.Fatalf("component %q type = %q, want %q", name, componentTypes[name], want)
		}
	}

	result, err = imp.Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
	})
	if err != nil {
		t.Fatalf("second Import returned error: %v", err)
	}
	if result.Imported != 0 {
		t.Fatalf("second Import imported %d items, want 0 duplicate creates", result.Imported)
	}
	gear, err = db.GetGear(ctx, gears[0].ID)
	if err != nil {
		t.Fatalf("GetGear after second import: %v", err)
	}
	if len(gear.Components) != 4 {
		t.Fatalf("gear.Components len after second import = %d, want 4", len(gear.Components))
	}
}

func TestGearImporterE2E_ConvertedNameNeedsReview(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	owner := insertStravaTestUser(t, db)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope,review_status)
 VALUES ($1,'Tour','bike.chain','bike','converted'), ($1,'Tour','bike','bike','none')`, owner); err != nil {
		t.Fatal(err)
	}
	source := memorySource{files: map[string][][]string{
		"bikes.csv":      {{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"}, {"Tour", "", "", ""}},
		"components.csv": {{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"}, {"Tour", "Kette", "", ""}},
	}}
	result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db})
	if err != nil || result.Imported != 0 || result.Open != 2 || len(result.Errors) > 0 {
		t.Fatalf("ambiguous name: %+v %v", result, err)
	}
	var review bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM import_log WHERE user_id=$1 AND status='skipped' AND skip_reason=$2)`, owner, database.ErrWorkshopPreviewRequired.Error()).Scan(&review); err != nil || !review {
		t.Fatalf("missing review notice: %v", err)
	}
}

// Records that only share a name are different items. A row finds its own
// record again, also after the record was edited.
func TestGearImporterE2E_KeepsSameNamesApart(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	owner := insertStravaTestUser(t, db)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope,brand) VALUES ($1,'Tour','bike','bike','Alpha'),($1,'Tour','shoes','shoes',NULL)`, owner); err != nil {
		t.Fatal(err)
	}
	bikes := [][]string{{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"}, {"Tour", "Beta", "One", ""}, {"Tour", "Beta", "Two", ""}}
	source := memorySource{files: map[string][][]string{"bikes.csv": bikes,
		"components.csv": {{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"}, {"Tour", "Kette", "", ""}, {"Unknown", "Kette", "", ""}},
	}}
	run := func(created, skipped, open int) []importutil.ReviewNote {
		t.Helper()
		result, err := (&GearImporter{}).Import(ctx, ImportParams{Source: source, UserID: owner, DB: db})
		if err != nil || len(result.Errors) > 0 || result.Imported != created || result.Skipped != skipped || result.Open != open {
			t.Fatalf("import: %+v %v", result, err)
		}
		return result.Kinds[0].Review
	}
	// Neither part names a single bike. Both bikes share their name with
	// one of another brand.
	if notes := run(2, 0, 2); len(notes) != 1 || notes[0].Reason != importutil.ReviewSimilar || notes[0].Count != 2 {
		t.Fatalf("similar gear not reported: %+v", notes)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET name='Renamed',brand='Gamma' WHERE user_id=$1 AND model='Two'`, owner); err != nil {
		t.Fatal(err)
	}
	run(0, 2, 2)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope,brand,model) VALUES ($1,'Old','bike','bike','B','M'),($1,'Old','bike','bike','B','M')`, owner); err != nil {
		t.Fatal(err)
	}
	source.files["bikes.csv"] = append(bikes, []string{"Old", "B", "M", ""})
	run(0, 2, 3)
	var count int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1`, owner).Scan(&count); err != nil || count != 6 {
		t.Fatalf("%d records, %v", count, err)
	}
}

// Every row of the export counts as created, skipped, open or failed, and an
// import that only met errors has failed.
func TestGearImporterE2E_CountsEveryRow(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	registry := NewRegistry()
	registry.Register(&GearImporter{})
	parts := [][]string{{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"},
		{"Gravel", "Kette", "", "Alpha"}, {"Gravel", "Kassette", "", "Beta"}, {"Sold bike", "Kette", "", "Gamma"}}
	source := memorySource{files: map[string][][]string{
		"bikes.csv":      {{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"}, {"Gravel", "", "", ""}},
		"shoes.csv":      nil,
		"components.csv": parts,
	}}
	found := registry.Detect(source)
	if want := []importutil.KindCount{{Kind: "gear", Found: 1}, {Kind: "parts", Found: 3}}; !found[0].Available || found[0].ItemCount != 4 || !reflect.DeepEqual(found[0].Kinds, want) {
		t.Fatalf("found: %+v", found)
	}
	owner := insertStravaTestUser(t, db)
	report, err := registry.RunModules(ctx, nil, ImportParams{Source: source, UserID: owner, DB: db})
	want := []importutil.KindResult{{Kind: "gear", Created: 1, Failed: 1,
		Failures: []importutil.ReviewNote{{Reason: importutil.FailedFileUnreadable, Count: 1, Names: []string{"shoes.csv"}}}}, {Kind: "parts", Created: 2, Open: 1,
		Review: []importutil.ReviewNote{{Reason: importutil.ReviewPartGear, Count: 1, Names: []string{"Sold bike: Kette Gamma"}}}}}
	if err != nil || !reflect.DeepEqual(report.Kinds, want) || len(report.Errors) != 1 || report.Failed() {
		t.Fatalf("report: %+v %v", report, err)
	}

	// Without an account no row can be stored.
	source.files = map[string][][]string{"bikes.csv": source.files["bikes.csv"]}
	report, err = registry.RunModules(ctx, nil, ImportParams{Source: source, UserID: uuid.NewString(), DB: db})
	if err != nil || !report.Failed() || report.Kinds[0].Failed != 1 || report.Kinds[0].Created != 0 ||
		len(report.Kinds[0].Failures) != 1 || report.Kinds[0].Failures[0].Reason != importutil.FailedEntryNotSaved {
		t.Fatalf("failed import: %+v %v", report, err)
	}
}

func TestGearImporterLeavesMissingColumnsEmpty(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	src := memorySource{files: map[string][][]string{"bikes.csv": {{"Fahrradname"}, {"Synthetic bike"}}}}
	result, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: src, UserID: userID, DB: db})
	if err != nil || result.Imported != 1 || len(result.Errors) != 0 {
		t.Fatalf("import = %+v, error %v", result, err)
	}
	var brand, model *string
	if err := db.Pool.QueryRow(t.Context(), `SELECT brand, model FROM gear WHERE user_id = $1`, userID).Scan(&brand, &model); err != nil {
		t.Fatal(err)
	}
	if brand != nil || model != nil {
		t.Fatalf("missing columns were filled with the first one: brand %v, model %v", brand, model)
	}
}
