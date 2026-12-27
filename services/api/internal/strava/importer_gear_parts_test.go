package strava

import (
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// eachWorkshopState runs a test for an account before and after its parts are
// kept in the workshop.
func eachWorkshopState(t *testing.T, db *database.DB, test func(t *testing.T, owner string)) {
	t.Helper()
	for _, switched := range []bool{false, true} {
		name := "before"
		if switched {
			name = "after"
		}
		t.Run(name, func(t *testing.T) {
			owner := insertStravaTestUser(t, db)
			if switched {
				if res, err := db.RunWorkshopTakeover(t.Context(), owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			test(t, owner)
		})
	}
}

// partsSource is an export with one bike and parts of it.
func partsSource(parts ...[]string) memorySource {
	rows := [][]string{{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"}}
	for _, part := range parts {
		rows = append(rows, append([]string{"Trail bike"}, part...))
	}
	return memorySource{files: map[string][][]string{
		"bikes.csv":      {{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"}, {"Trail bike", "", "", ""}},
		"components.csv": rows,
	}}
}

// partTypes lists the account's parts by name with their type, and how many
// there are.
func partTypes(t *testing.T, db *database.DB, owner string) (map[string]string, int) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `SELECT name,coalesce(nullif(type_key,''),type) FROM gear_components WHERE user_id=$1`, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	types, count := map[string]string{}, 0
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		types[name] = typ
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return types, count
}

// The wording of an export names a part by its place, in singular or plural and
// in several languages. Repeated rows are separate parts, and a type the account
// chose stays.
func TestGearImporterPartTypes(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	eachWorkshopState(t, db, func(t *testing.T, owner string) {
		parts := [][]string{
			{"Bremsbeläge", "Alpha", "One"}, {"Bremsbeläge", "Alpha", "One"},
			{"Kette", "Alpha", ""}, {"Kette", "Beta", ""},
			{"Hintere Kettenschaltung", "Alpha", ""},
			{"Vordere Stoßdämpfer", "Alpha", ""},
			{"Bremsscheiben", "Alpha", ""},
			{"Kettenradgarnitur", "Alpha", ""},
			{"Front Derailleur", "Alpha", ""},
			{"Brake Pads", "Alpha", ""},
		}
		run := func(created int) {
			t.Helper()
			result, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: partsSource(parts...), UserID: owner, DB: db})
			if err != nil || len(result.Errors) > 0 || result.Open != 0 || result.Kinds[1].Created != created || result.Kinds[1].Skipped != len(parts)-created {
				t.Fatalf("import: %+v %v", result, err)
			}
		}
		run(len(parts))
		want := map[string]string{
			"Bremsbeläge One":         "bike.brake_pads",
			"Kette":                   "bike.chain",
			"Hintere Kettenschaltung": "bike.rear_derailleur",
			"Vordere Stoßdämpfer":     "bike.fork",
			"Bremsscheiben":           "bike.brake_rotor",
			"Kettenradgarnitur":       "bike.crank_arms",
			"Front Derailleur":        "bike.front_derailleur",
			"Brake Pads":              "bike.brake_pads",
		}
		if types, count := partTypes(t, db, owner); !maps.Equal(types, want) || count != len(parts) {
			t.Fatalf("%d parts: %v", count, types)
		}
		run(0)
		parts = append(parts, parts[0])
		run(1)

		var id string
		if err := db.Pool.QueryRow(t.Context(), `SELECT id FROM gear_components WHERE user_id=$1 AND name='Vordere Stoßdämpfer'`, owner).Scan(&id); err != nil {
			t.Fatal(err)
		}
		chosen := "bike.shock"
		if _, err := db.UpdateComponent(t.Context(), id, nil, &chosen, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		run(0)
		want["Vordere Stoßdämpfer"] = chosen
		if types, count := partTypes(t, db, owner); !maps.Equal(types, want) || count != len(parts) {
			t.Fatalf("after choosing a type: %d parts: %v", count, types)
		}
	})
}

func TestGearImporterOpenPartMatches(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	for name, statuses := range map[string][]string{
		"several candidates":        {"none", "none"},
		"missing merge destination": {"converted"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			owner := insertStravaTestUser(t, db)
			chain := []string{"Kette", "", "One"}
			params := ImportParams{Source: partsSource(chain), UserID: owner, DB: db}
			imp := &GearImporter{}
			if result, err := imp.Import(ctx, params); err != nil || result.Imported != 2 {
				t.Fatalf("initial import: %+v %v", result, err)
			}
			// Existing parts from outside the export have no matching source ID.
			for _, status := range statuses {
				if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_components (gear_id, name, type, model, review_status)
 SELECT id, 'Kassette Two', 'bike.cassette', 'Two', $2 FROM gear WHERE user_id=$1`, owner, status); err != nil {
					t.Fatal(err)
				}
			}
			params.Source = partsSource(chain, []string{"Kassette", "", "Two"}, []string{"Bremsbeläge", "", "Three"})
			result, err := imp.Import(ctx, params)
			want := importutil.KindResult{Kind: "parts", Created: 1, Skipped: 1, Open: 1,
				Review: []importutil.ReviewNote{{Reason: importutil.ReviewGearMatch, Count: 1, Names: []string{"Trail bike: Kassette Two"}}}}
			if err != nil || len(result.Errors) != 0 || result.Open != 1 || len(result.Kinds) != 2 || !reflect.DeepEqual(result.Kinds[1], want) {
				t.Fatalf("mixed import: %+v %v, want parts %+v", result, err, want)
			}
			if _, count := partTypes(t, db, owner); count != len(statuses)+2 {
				t.Fatalf("got %d parts, want only one new part", count)
			}
		})
	}
}

// Several imports of the same export at the same time create every item once.
func TestGearImporterAtTheSameTime(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	eachWorkshopState(t, db, func(t *testing.T, owner string) {
		source := partsSource([]string{"Kette", "", "One"}, []string{"Kette", "", "One"}, []string{"Kassette", "", ""}, []string{"Bremsbeläge", "", ""})
		const imports = 3
		results := make([]*ImportResult, imports)
		errs := make([]error, imports)
		var wg sync.WaitGroup
		for i := range imports {
			wg.Go(func() {
				results[i], errs[i] = (&GearImporter{}).Import(t.Context(), ImportParams{Source: source, UserID: owner, DB: db})
			})
		}
		wg.Wait()
		created := 0
		for i, result := range results {
			if errs[i] != nil || len(result.Errors) > 0 || result.Open != 0 {
				t.Fatalf("import %d: %+v %v", i+1, result, errs[i])
			}
			created += result.Imported
		}
		var bikes int
		if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM gear WHERE user_id=$1`, owner).Scan(&bikes); err != nil {
			t.Fatal(err)
		}
		if _, parts := partTypes(t, db, owner); parts != 4 || bikes != 1 || created != 5 {
			t.Fatalf("%d bikes, %d parts, %d reported as created", bikes, parts, created)
		}
	})
}

// The parts of a bike are recorded together or not at all.
func TestGearImporterPartsOfBikeTogether(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	eachWorkshopState(t, db, func(t *testing.T, owner string) {
		// The database refuses the text of the second row.
		source := partsSource([]string{"Kette", "", ""}, []string{"Kassette", "", "\x00"})
		result, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: source, UserID: owner, DB: db})
		if err != nil || len(result.Errors) != 1 || result.Kinds[1].Failed != 2 || result.Kinds[1].Created != 0 {
			t.Fatalf("import: %+v %v", result, err)
		}
		if types, count := partTypes(t, db, owner); count != 0 {
			t.Fatalf("parts of a failed import: %v", types)
		}
	})
}

// A file whose rows cannot be told apart without a missing column is left out
// with a notice. The other files are imported, and other columns may be missing.
func TestGearImporterMissingColumns(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	eachWorkshopState(t, db, func(t *testing.T, owner string) {
		source := memorySource{files: map[string][][]string{
			"bikes.csv":      {{"Fahrradname"}, {"Trail bike"}},
			"shoes.csv":      {{"Schuhmarke", "Schoenmodel"}, {"Alpha", "One"}, {"Beta", "Two"}},
			"components.csv": {{"Komponentenart", "Fahrradname"}, {"Kette", "Trail bike"}},
		}}
		result, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: source, UserID: owner, DB: db})
		notice := []importutil.ReviewNote{{Reason: importutil.FailedFileUnreadable, Count: 1, Names: []string{"shoes.csv"}}}
		if err != nil || len(result.Errors) != 1 || result.Kinds[0].Created != 1 || !reflect.DeepEqual(result.Kinds[0].Failures, notice) || result.Kinds[1].Created != 1 {
			t.Fatalf("import: %+v %v", result, err)
		}
		var names string
		if err := db.Pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws('/',name,brand,model),',') FROM gear WHERE user_id=$1`, owner).Scan(&names); err != nil || names != "Trail bike" {
			t.Fatalf("gear: %q %v", names, err)
		}

		source.files["components.csv"] = [][]string{{"Fahrradname", "Komponentenmarke"}, {"Trail bike", "Alpha"}}
		delete(source.files, "shoes.csv")
		result, err = (&GearImporter{}).Import(t.Context(), ImportParams{Source: source, UserID: owner, DB: db})
		if _, count := partTypes(t, db, owner); err != nil || result.Kinds[1].Failed != 1 || count != 1 {
			t.Fatalf("import without part types: %d parts, %+v %v", count, result, err)
		}
	})
}

// A value the export does not list stays unknown. It is never read from the
// first column.
func TestActivitiesImportMissingColumns(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	owner := insertStravaTestUser(t, db)
	svc := importer.NewService(db, nil, nil)
	defer svc.Close()
	source := memorySource{files: map[string][][]string{
		"activities.csv": {{"Activity ID", "Activity Date", "Activity Type"}, {"101", "13.08.2019, 09:00:00", "Ride"}},
	}}
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: source, UserID: owner, DB: db, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}})
	if err != nil || len(result.Errors) != 0 || result.Imported != 1 {
		t.Fatalf("import: %+v %v", result, err)
	}
	var values []float64
	var title string
	if err := db.Pool.QueryRow(t.Context(), `SELECT ARRAY[coalesce(distance_m,0),coalesce(elevation_gain_m,0),coalesce(max_elevation_m,0),coalesce(max_speed_ms,0),
 coalesce(avg_heart_rate,0),coalesce(max_heart_rate,0),coalesce(avg_cadence,0),coalesce(total_calories,0)]::float8[], coalesce(title,'')
 FROM activities WHERE user_id=$1`, owner).Scan(&values, &title); err != nil {
		t.Fatal(err)
	}
	if slices.Max(values) != 0 || title == "101" {
		t.Fatalf("values of missing columns: %v, title %q", values, title)
	}
}

// An activity that holds only the number of its gear gets the gear that other
// activities name together with this number.
func TestActivitiesImportResolvesGearNumber(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	eachWorkshopState(t, db, func(t *testing.T, owner string) {
		day := func(offset int) string {
			return time.Now().UTC().AddDate(0, 0, offset).Format("02.01.2006, 15:04:05")
		}
		source := memorySource{files: map[string][][]string{
			"bikes.csv": {{"Bike Name"}, {"Gravel"}, {"Road"}},
			"activities.csv": {{"Activity ID", "Activity Date", "Activity Type", "Activity Name", "Activity Gear", "Gear"},
				{"101", day(1), "Ride", "Number", "", "4711.0"},
				{"102", day(2), "Ride", "Both", "Gravel", "4711.0"},
				{"103", day(3), "Ride", "Other number", "", "4712.0"},
				{"104", day(4), "Ride", "Unknown number", "", "4713.0"},
				{"105", day(5), "Ride", "Both", "Road", "4712.0"}},
		}}
		svc := importer.NewService(db, nil, nil)
		defer svc.Close()
		params := ImportParams{Source: source, UserID: owner, DB: db, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
		if result, err := (&GearImporter{}).Import(t.Context(), params); err != nil || result.Imported != 2 {
			t.Fatalf("gear: %+v %v", result, err)
		}
		result, err := (&ActivitiesImporter{}).Import(t.Context(), params)
		if err != nil || len(result.Errors) != 0 || result.Imported != 5 {
			t.Fatalf("activities: %+v %v", result, err)
		}
		if notice := []importutil.ReviewNote{{Reason: importutil.ReviewActivityGear, Count: 1, Names: []string{"Unknown number"}}}; !reflect.DeepEqual(result.Review, notice) {
			t.Fatalf("review: %+v", result.Review)
		}
		var got string
		if err := db.Pool.QueryRow(t.Context(), `SELECT string_agg(a.title||'='||g.name,',' ORDER BY a.started_at) FROM activity_gear_assignments s
 JOIN activities a ON a.id=s.activity_id JOIN gear g ON g.id=s.gear_id WHERE s.user_id=$1`, owner).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != "Number=Gravel,Both=Gravel,Other number=Road,Both=Road" {
			t.Fatalf("gear of the activities: %s", got)
		}
	})
}
