package strava

import (
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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
