package garmin

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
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

// garminSportsTest imports gear into an account and reads what automatic
// assignment makes of it.
type garminSportsTest struct {
	db    *database.DB
	owner string
}

func newGarminSportsTest(t *testing.T) garminSportsTest {
	t.Helper()
	db, owner := garminGearTestDB(t)
	return garminSportsTest{db, owner}
}

func (x garminSportsTest) takeOver(t *testing.T) {
	t.Helper()
	if res, err := x.db.RunWorkshopTakeover(t.Context(), x.owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
}

func (x garminSportsTest) load(t *testing.T, export string) {
	t.Helper()
	result, err := (&GearImporter{}).Import(t.Context(), ImportParams{Source: writeGarminGearFixture(t, export), UserID: x.owner, DB: x.db})
	if err != nil || len(result.Errors) > 0 {
		t.Fatalf("import: %+v %v", result, err)
	}
}

// check compares the type and the sports stored for imported gear.
func (x garminSportsTest) check(t *testing.T, garminID, typeKey string, sports ...gear.GearDefaultPredicate) string {
	t.Helper()
	id, err := x.db.FindGearIDByGarminID(t.Context(), x.owner, garminID)
	if err != nil || id == "" {
		t.Fatalf("gear %s: %q %v", garminID, id, err)
	}
	item, err := x.db.GetGear(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if sports == nil {
		sports = []gear.GearDefaultPredicate{}
	}
	if item.Type != typeKey || !reflect.DeepEqual(item.ApplicableSportPredicates, sports) {
		t.Fatalf("gear %s: type %q sports %+v, want %q %+v", garminID, item.Type, item.ApplicableSportPredicates, typeKey, sports)
	}
	return id
}

// activity records an activity, lets the gear of its sport be assigned to it
// and returns the activity and its main gear.
func (x garminSportsTest) activity(t *testing.T, sportType, subType string) (id, gearID string) {
	t.Helper()
	id = uuid.NewString()
	if _, err := x.db.Pool.Exec(t.Context(), `INSERT INTO activities(id,user_id,sport_type,title,started_at,distance_m) VALUES($1,$2,$3,'Synthetic',$4,1200)`,
		id, x.owner, sportType, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := x.db.AssignGearByRulesForActivity(t.Context(), x.owner, id, sportType, subType, sport.ModifierValues{}); err != nil {
		t.Fatal(err)
	}
	return id, x.primary(t, id)
}

func (x garminSportsTest) primary(t *testing.T, activityID string) (gearID string) {
	t.Helper()
	if err := x.db.Pool.QueryRow(t.Context(), `SELECT coalesce((SELECT gear_id::text FROM activity_gear_assignments
 WHERE user_id=$1 AND activity_id=$2 AND role_key='primary'),'')`, x.owner, activityID).Scan(&gearID); err != nil {
		t.Fatal(err)
	}
	return gearID
}

// Gear the export lists without default sports is not assigned on its own,
// whether or not the account is kept in the workshop. The sports of an export
// and those the user chose stay.
func TestGarminGearWithoutExportSportsIsNotAssigned(t *testing.T) {
	const export = `[{"gearDTOS":[
 {"gearPk":1,"uuid":"shoes-1","customMakeModel":"Shoes","gearTypeName":"RUNNING_SHOES"},
 {"gearPk":2,"uuid":"bike-1","customMakeModel":"Bike","gearTypeName":"ROAD_BIKE"},
 {"gearPk":3,"uuid":"unknown-1","customMakeModel":"Trail","gearTypeName":"TRAIL_RUNNING_SHOES"}],
 "gearActivityTypeDTOS":[{"gearPk":2,"activityType":{"typeKey":"mountain_biking"}},
 {"gearPk":3,"activityType":{"typeKey":"definitely_unknown"}}]}]`
	mountain := gear.GearDefaultPredicate{SportType: "cycling", SubType: new("mountain")}
	for name, workshop := range map[string]bool{"workshop": true, "without workshop": false} {
		t.Run(name, func(t *testing.T) {
			x := newGarminSportsTest(t)
			if workshop {
				x.takeOver(t)
			}
			x.load(t, export)
			shoes := x.check(t, "shoes-1", "shoes.running")
			bike := x.check(t, "bike-1", "bike.road", mountain)
			x.check(t, "unknown-1", "shoes.running.trail")

			run, assigned := x.activity(t, "running", "")
			if assigned != "" {
				t.Fatalf("gear without sports was assigned: %s", assigned)
			}
			if _, assigned := x.activity(t, "cycling", "mountain"); assigned != bike {
				t.Fatalf("ride got %q, want the bike of the export's sport", assigned)
			}
			if err := x.db.AssignManualActivityGear(t.Context(), x.owner, run, shoes); err != nil {
				t.Fatal(err)
			}

			running := gear.GearDefaultPredicate{SportType: "running"}
			for id, sports := range map[string][]gear.GearDefaultPredicate{shoes: {running}, bike: {}} {
				if _, err := x.db.UpdateGear(t.Context(), id, &model.GearUpdate{ApplicableSportPredicates: &sports}); err != nil {
					t.Fatal(err)
				}
			}
			x.load(t, export)
			x.check(t, "shoes-1", "shoes.running", running)
			x.check(t, "bike-1", "bike.road")
			if got := x.primary(t, run); got != shoes {
				t.Fatalf("manual assignment became %q", got)
			}
			if _, assigned := x.activity(t, "running", ""); assigned != shoes {
				t.Fatalf("run got %q, want the shoes the user chose for it", assigned)
			}
			if _, assigned := x.activity(t, "cycling", "mountain"); assigned != "" {
				t.Fatalf("ride got %q after the user cleared the sports", assigned)
			}
		})
	}
}

// A later import with a more precise type corrects the type only, also for
// gear recorded before the takeover.
func TestGarminTypeCorrectionKeepsSports(t *testing.T) {
	export := func(shoes, bike, motor string) string {
		return `[{"gearDTOS":[{"gearPk":1,"uuid":"shoes-1","customMakeModel":"Shoes","gearTypeName":"` + shoes + `"},
 {"gearPk":2,"uuid":"bike-1","customMakeModel":"Bike","gearTypeName":"` + bike + `"},
 {"gearPk":3,"uuid":"motor-1","customMakeModel":"Motor","gearTypeName":"` + motor + `"},
 {"gearPk":4,"uuid":"chosen-1","customMakeModel":"Chosen","gearTypeName":"` + shoes + `"},
 {"gearPk":5,"uuid":"cleared-1","customMakeModel":"Cleared","gearTypeName":"` + bike + `"}],
 "gearActivityTypeDTOS":[{"gearPk":2,"activityType":{"typeKey":"cycling"}},{"gearPk":5,"activityType":{"typeKey":"cycling"}}]}]`
	}
	// The sport of the export is also the default of the broad type.
	cycling, hiking := gear.GearDefaultPredicate{SportType: "cycling"}, gear.GearDefaultPredicate{SportType: "hiking"}
	for name, steps := range map[string]struct{ before, after bool }{
		"without workshop":             {},
		"imported before the takeover": {after: true},
		"imported after the takeover":  {before: true},
	} {
		t.Run(name, func(t *testing.T) {
			x := newGarminSportsTest(t)
			if steps.before {
				x.takeOver(t)
			}
			x.load(t, export("SHOES", "BIKE", "BIKE"))
			x.check(t, "shoes-1", "shoes")
			x.check(t, "bike-1", "bike", cycling)
			for id, sports := range map[string][]gear.GearDefaultPredicate{
				x.check(t, "chosen-1", "shoes"):          {hiking},
				x.check(t, "cleared-1", "bike", cycling): {},
			} {
				if _, err := x.db.UpdateGear(t.Context(), id, &model.GearUpdate{ApplicableSportPredicates: &sports}); err != nil {
					t.Fatal(err)
				}
			}
			if steps.after {
				x.takeOver(t)
			}
			x.load(t, export("RUNNING_SHOES", "ROAD_BIKE", "E_BIKE"))
			x.check(t, "shoes-1", "shoes.running")
			x.check(t, "bike-1", "bike.road", cycling)
			x.check(t, "chosen-1", "shoes.running", hiking)
			x.check(t, "cleared-1", "bike.road")
			motor, err := x.db.GetGear(t.Context(), x.check(t, "motor-1", "bike"))
			if err != nil || motor.Modifiers["is_electric"] != true {
				t.Fatalf("electric bike: %+v %v", motor, err)
			}
			if _, assigned := x.activity(t, "running", ""); assigned != "" {
				t.Fatalf("corrected gear without sports was assigned: %s", assigned)
			}
		})
	}
}

// The entries for one item can be spread over several sections or files, and
// only a later one may name its default sports.
func TestGarminGearTakesSportsFromLaterEntry(t *testing.T) {
	x := newGarminSportsTest(t)
	x.takeOver(t)
	x.load(t, `[{"gearDTOS":[{"gearPk":1,"uuid":"shoes-1","customMakeModel":"Shoes","gearTypeName":"SHOES"}]},
 {"gearDTOS":[{"gearPk":1,"customMakeModel":"Shoes","gearTypeName":"RUNNING_SHOES"}],
  "gearActivityTypeDTOS":[{"gearPk":1,"activityType":{"typeKey":"hiking"}}]},
 {"gearDTOS":[{"gearPk":1,"uuid":"shoes-1","customMakeModel":"Shoes","gearTypeName":"SHOES"}],
  "gearActivityTypeDTOS":[{"gearPk":1,"activityType":{"typeKey":"cycling"}}]}]`)
	x.check(t, "shoes-1", "shoes.running", gear.GearDefaultPredicate{SportType: "hiking"})
}
