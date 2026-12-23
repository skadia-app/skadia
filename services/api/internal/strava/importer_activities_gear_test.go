package strava

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Gear the export leaves open is offered for review and never assigned.
func TestActivitiesImportOffersOpenGear(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	owner := insertStravaTestUser(t, db)
	if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	src := memorySource{files: map[string][][]string{
		"bikes.csv": {{"Bike Name", "Bike Brand", "Bike Model", "Bike Default Sport Types"}, {"Tour", "Alpha", "", ""}, {"Tour", "Beta", "", ""}, {"Gravel", "", "", ""}},
		"activities.csv": {{"", "Activity ID", "Activity Date", "Activity Type", "Activity Name", "Filename", "Elapsed Time", "Activity Gear", "Gear"},
			{"", "101", "13.08.2019, 09:00:00", "Ride", "Two bikes", "", "3600", "Tour", "4711.0"},
			{"", "102", "14.08.2019, 09:00:00", "Ride", "Unknown bike", "", "3600", "Sold", ""},
			{"", "103", "15.08.2019, 09:00:00", "Ride", "Without bike", "", "3600", "", ""}},
	}}
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()
	params := ImportParams{Source: src, DB: db, UserID: owner, ImportService: svc, ShadowFS: fs, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
	if result, err := (&GearImporter{}).Import(ctx, params); err != nil || result.Imported != 3 {
		t.Fatalf("gear: %+v %v", result, err)
	}
	result, err := (&ActivitiesImporter{}).Import(ctx, params)
	if err != nil || len(result.Errors) != 0 || result.Imported != 3 {
		t.Fatalf("activities: %+v %v", result, err)
	}
	if len(result.Review) != 2 || result.Review[0].Reason != importutil.ReviewNewActivity || result.Review[0].Names[0] != "Two bikes" ||
		result.Review[1].Reason != importutil.ReviewActivityGear || result.Review[1].Names[0] != "Unknown bike" {
		t.Fatalf("review notes: %+v", result.Review)
	}
	var proposed, assigned int
	if err := db.Pool.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM workshop_assignment_reviews r JOIN activities a ON a.id=r.activity_id JOIN gear g ON g.id=r.gear_id
  WHERE r.user_id=$1 AND a.title='Two bikes' AND g.name='Tour'),
 (SELECT count(*) FROM activity_gear_assignments WHERE user_id=$1)`, owner).Scan(&proposed, &assigned); err != nil {
		t.Fatal(err)
	}
	if proposed != 2 || assigned != 0 {
		t.Fatalf("proposed=%d assigned=%d", proposed, assigned)
	}

	// The next export names the gear of an activity that is already there.
	src.files["activities.csv"][3][7] = "Gravel"
	again := func(want int) {
		t.Helper()
		result, err := (&ActivitiesImporter{}).Import(ctx, params)
		if err != nil || len(result.Errors) != 0 || result.Imported != 0 || result.Skipped != 3 {
			t.Fatalf("repeated import: %+v %v", result, err)
		}
		known := 0
		for _, note := range result.Review {
			if note.Reason == importutil.ReviewKnownActivity {
				known = note.Count
			}
		}
		var found bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_assignment_reviews r JOIN activities a ON a.id=r.activity_id
 JOIN gear g ON g.id=r.gear_id WHERE r.user_id=$1 AND a.title='Without bike' AND g.name='Gravel' AND r.source='import')
 AND NOT EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=$1 AND source<>'user')`, owner).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if known != want || found != (want == 1) {
			t.Fatalf("%d known activities reported, proposed %v, want %d", known, found, want)
		}
	}
	again(1)

	// Rejected gear is not offered again, and a manual choice stays.
	var activity, gravel, tour string
	if err := db.Pool.QueryRow(ctx, `SELECT r.activity_id::text,r.gear_id::text,(SELECT min(id::text) FROM gear WHERE user_id=$1 AND name='Tour')
 FROM workshop_assignment_reviews r JOIN gear g ON g.id=r.gear_id WHERE r.user_id=$1 AND g.name='Gravel'`, owner).Scan(&activity, &gravel, &tour); err != nil {
		t.Fatal(err)
	}
	commitWorkshopTest(t, db, owner, database.WorkshopChange{Kind: "assignmentReview", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: workshop.GearTarget, ID: gravel},
		Data: json.RawMessage(`{"review":{"activityId":"` + activity + `","decision":"reject"}}`)})
	again(0)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,'primary','user')`, owner, activity, tour); err != nil {
		t.Fatal(err)
	}
	src.files["activities.csv"][3][7] = "Tour"
	again(0)
}

// Gear that is known to be in use is assigned before and after the switch. A
// known activity that gains data is reported when its gear is only proposed.
func TestActivitiesImportAssignsKnownGear(t *testing.T) {
	for name, switched := range map[string]bool{"before the switch": false, "after the switch": true} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := &database.DB{Pool: testdb.Open(t)}
			owner := insertStravaTestUser(t, db)
			if switched {
				if res, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			day := func(offset int) string {
				return time.Now().UTC().AddDate(0, 0, offset).Format("02.01.2006, 15:04:05")
			}
			known, open := day(-3), day(1)
			src := memorySource{files: map[string][][]string{
				"bikes.csv": {{"Bike Name", "Bike Brand", "Bike Model", "Bike Default Sport Types"}, {"Gravel", "", "", ""}},
				"activities.csv": {{"", "Activity ID", "Activity Date", "Activity Type", "Activity Name", "Filename", "Elapsed Time", "Activity Gear", "Distance"},
					{"", "201", known, "Ride", "Past", "", "3600", "", ""},
					{"", "202", open, "Ride", "Upcoming", "", "3600", "Gravel", ""}},
			}}
			svc := importer.NewService(db, nil, nil)
			defer svc.Close()
			params := ImportParams{Source: src, DB: db, UserID: owner, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategyEnrichMissing}}
			if result, err := (&GearImporter{}).Import(ctx, params); err != nil || result.Imported != 1 {
				t.Fatalf("gear: %+v %v", result, err)
			}
			if result, err := (&ActivitiesImporter{}).Import(ctx, params); err != nil || result.Imported != 2 || len(result.Review) != 0 {
				t.Fatalf("activities: %+v %v", result, err)
			}
			assigned := func(title string) (role string) {
				t.Helper()
				if err := db.Pool.QueryRow(ctx, `SELECT coalesce((SELECT s.role_key||'/'||s.source FROM activity_gear_assignments s JOIN activities a ON a.id=s.activity_id
 WHERE s.user_id=$1 AND a.title=$2),'')`, owner, title).Scan(&role); err != nil {
					t.Fatal(err)
				}
				return role
			}
			if got := assigned("Upcoming"); got != "primary/import" {
				t.Fatalf("known gear: %q", got)
			}

			row := src.files["activities.csv"][1]
			row[7], row[8] = "Gravel", "20,5"
			result, err := (&ActivitiesImporter{}).Import(ctx, params)
			if err != nil || result.Imported != 0 || len(result.Errors) != 0 {
				t.Fatalf("repeated import: %+v %v", result, err)
			}
			var gained bool
			if err := db.Pool.QueryRow(ctx, `SELECT distance_m>0 FROM activities WHERE user_id=$1 AND title='Past'`, owner).Scan(&gained); err != nil || !gained {
				t.Fatalf("activity gained no data: %v", err)
			}
			if !switched {
				if got := assigned("Past"); got != "primary/import" || len(result.Review) != 0 {
					t.Fatalf("enriched activity: %q, %+v", got, result.Review)
				}
				return
			}
			if got := assigned("Past"); got != "" || len(result.Review) != 1 || result.Review[0].Reason != importutil.ReviewKnownActivity || result.Review[0].Names[0] != "Past" {
				t.Fatalf("enriched activity: %q, %+v", got, result.Review)
			}
		})
	}
}

// A recording with several sports gets its gear once, also when its first
// import was interrupted before the last leg.
func TestActivitiesImportCompletesRecordingGear(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	eachWorkshopState(t, db, func(t *testing.T, owner string) {
		ctx := t.Context()
		start := time.Now().UTC().AddDate(0, 0, 1).Truncate(time.Second)
		dir := t.TempDir()
		for name, content := range map[string][]byte{
			"bikes.csv": []byte("Bike Name\nGravel\n"),
			"activities.csv": []byte("Activity ID,Activity Date,Activity Name,Activity Type,Filename,Activity Gear\n" +
				`401,"` + start.Format("Jan 2, 2006, 3:04:05 PM") + `",Synthetic brick,Triathlon,401.fit,Gravel` + "\n"),
			"401.fit": multisportFIT(t, start, 1),
		} {
			if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		svc := importer.NewService(db, nil, nil)
		defer svc.Close()
		params := ImportParams{Source: NewDirSource(dir), DB: db, UserID: owner, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
		if result, err := (&GearImporter{}).Import(ctx, params); err != nil || result.Imported != 1 {
			t.Fatalf("gear: %+v %v", result, err)
		}
		run := func(step string, imported int) {
			t.Helper()
			result, err := (&ActivitiesImporter{}).Import(ctx, params)
			if err != nil || len(result.Errors) != 0 || len(result.Review) != 0 || result.Imported != imported || result.Imported+result.Skipped != 1 {
				t.Fatalf("%s: %+v %v, want %d imported", step, result, err, imported)
			}
			var gear string
			var activities int
			if err := db.Pool.QueryRow(ctx, `SELECT coalesce(string_agg(a.sport_type||'/'||s.role_key||'/'||s.source,','),''), max(g.total_activities)
 FROM activity_gear_assignments s JOIN activities a ON a.id=s.activity_id JOIN gear g ON g.id=s.gear_id WHERE s.user_id=$1`, owner).Scan(&gear, &activities); err != nil {
				t.Fatal(err)
			}
			if gear != "cycling/primary/import" || activities != 1 {
				t.Fatalf("%s: gear %q used %d times, want it once on the ride", step, gear, activities)
			}
		}
		run("first import", 1)
		// As if the import had stopped before the run.
		if _, err := db.Pool.Exec(ctx, `WITH leg AS (DELETE FROM activities WHERE user_id=$1 AND sport_type='running')
 UPDATE activities SET import_pending_hash=file_hash WHERE user_id=$1 AND parent_id IS NULL`, owner); err != nil {
			t.Fatal(err)
		}
		run("completed import", 1)
		run("repeated import", 0)
	})
}
