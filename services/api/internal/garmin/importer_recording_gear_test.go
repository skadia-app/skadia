package garmin

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// writeRecordingGearExport writes a ride followed by a run as one recording
// that names a bike and shoes for the whole. Another gear file of the export is
// unreadable, so what it says about the legs is unknown.
func writeRecordingGearExport(t *testing.T, start time.Time) *DirSource {
	t.Helper()
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"athlete@example.com_9960001.fit": encodeSyntheticMultisportFIT(t, start)})
	writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(
		`[{"summarizedActivitiesExport":[{"activityId":5500001,"startTimeGmt":%d}]}]`, start.UnixMilli()))
	writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
  "gearDTOS":[
    {"gearPk":2001,"uuid":"ef12b001-16a1-4180-b5ef-d9bb4e64c0a1","gearTypeName":"Bike","gearStatusName":"active","customMakeModel":"Test bike"},
    {"gearPk":2002,"uuid":"ef12b002-16a1-4180-b5ef-d9bb4e64c0a2","gearTypeName":"Shoes","gearStatusName":"active","customMakeModel":"Test shoes"}
  ],
  "gearActivityDTOs":{"2001":[{"activityId":5500001,"gearPk":2001}],"2002":[{"activityId":5500001,"gearPk":2002}]}
}]`)
	writeGarminFitnessFile(t, dir, "broken_gear.json", `{`)
	return NewDirSource(dir)
}

// The bike belongs to the ride, and rules see it there. Everyday shoes fit both
// legs: they stay with the recording, or the account decides after the switch.
func TestGarminRecordingGear(t *testing.T) {
	inBothAccountStates(t, func(t *testing.T, db *database.DB, userID string, start time.Time) {
		ctx := t.Context()
		switched, err := db.WorkshopTakenOver(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		svc := importer.NewService(db, nil, nil)
		t.Cleanup(svc.Close)
		params := ImportParams{DB: db, UserID: userID, Source: writeRecordingGearExport(t, start), ImportService: svc}
		if res, err := (&GearImporter{}).Import(ctx, params); err != nil || res.Imported != 2 {
			t.Fatalf("gear import = %+v, %v", res, err)
		}
		list := func(table string) (got []string) {
			t.Helper()
			if err := db.Pool.QueryRow(ctx, `SELECT coalesce(array_agg(a.sport_type||':'||g.name||':'||s.role_key||':'||('gear'=ANY(a.rule_unavailable_sources))::text ORDER BY a.started_at,a.sport_type),'{}')
				FROM `+table+` s JOIN activities a ON a.id=s.activity_id JOIN gear g ON g.id=s.gear_id WHERE s.user_id=$1`, userID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			return got
		}
		for run := range 2 {
			res, err := (&ActivitiesImporter{}).Import(ctx, params)
			if err != nil || res.Imported != 2-2*run {
				t.Fatalf("import %d = %+v, %v", run, res, err)
			}
			want, proposed := []string{"cycling:Test bike:primary:false", "multisport:Test shoes:primary:false"}, []string{}
			if switched {
				want, proposed = want[:1], []string{"cycling:Test shoes:worn:false", "running:Test shoes:primary:true"}
			}
			if got := list("activity_gear_assignments"); !slices.Equal(got, want) {
				t.Errorf("import %d: gear %q, want %q", run, got, want)
			}
			if got := list("workshop_assignment_reviews"); !slices.Equal(got, proposed) {
				t.Errorf("import %d: proposals %q, want %q", run, got, proposed)
			}
		}
	})
}

// The account is told about gear that was put away at the time, and about
// proposals for new and known activities.
func TestGarminGearNotes(t *testing.T) {
	ctx := t.Context()
	db, userID := garminGearTestDB(t)
	if res, err := db.RunWorkshopTakeover(ctx, userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	past, future := time.Now().UTC().Add(-48*time.Hour).Truncate(time.Second), time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{
		"athlete@example.com_9970001.tcx": syntheticTCX("Biking", past),
		"athlete@example.com_9970002.tcx": syntheticTCX("Biking", future),
	})
	writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(
		`[{"summarizedActivitiesExport":[{"activityId":5600001,"startTimeGmt":%d},{"activityId":5600002,"startTimeGmt":%d}]}]`, past.UnixMilli(), future.UnixMilli()))
	writeGarminFitnessFile(t, dir, "athlete_gear.json", `[{
  "gearDTOS":[{"gearPk":3001,"uuid":"ef12c001-16a1-4180-b5ef-d9bb4e64c0a1","gearTypeName":"Bike","gearStatusName":"active","customMakeModel":"Test bike"}],
  "gearActivityDTOs":{"3001":[{"activityId":5600001,"gearPk":3001},{"activityId":5600002,"gearPk":3001}]}
}]`)
	params := ImportParams{DB: db, UserID: userID, Source: NewDirSource(dir), ImportService: svc}
	if res, err := (&GearImporter{}).Import(ctx, params); err != nil || res.Imported != 1 {
		t.Fatalf("gear import = %+v, %v", res, err)
	}
	bike, err := db.FindGearIDByGarminID(ctx, userID, "ef12c001-16a1-4180-b5ef-d9bb4e64c0a1")
	if err != nil {
		t.Fatal(err)
	}
	view, err := db.WorkshopView(ctx, userID, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{
		{Kind: "status", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "gear", ID: bike}, Data: json.RawMessage(`{"state":"retired"}`)}}}
	preview, err := db.PreviewWorkshop(ctx, userID, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, userID, r); err != nil {
		t.Fatal(err)
	}
	notes := func() map[string]string {
		t.Helper()
		res, err := (&ActivitiesImporter{}).Import(ctx, params)
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("import = %+v, %v", res, err)
		}
		out := map[string]string{}
		for _, note := range res.Review {
			if note.Count != 1 {
				t.Errorf("%s: %+v", note.Reason, note)
			}
			out[note.Reason] = note.Names[0]
		}
		return out
	}
	want := func(step string, got, want map[string]string) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: notes %v, want %v", step, got, want)
		}
	}
	// The notes name the calendar day of the stored activity, which is not the
	// one in UTC around midnight.
	day := func(start time.Time) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `SELECT id::text FROM activities WHERE user_id=$1 AND started_at=$2`, userID, start).Scan(&id); err != nil {
			t.Fatal(err)
		}
		d, err := db.ActivityDay(ctx, userID, id, start)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := notes()
	recorded, retired := day(past), day(future)
	want("first import", first, map[string]string{importutil.ReviewNewActivity: recorded, importutil.ReviewInactiveGear: retired})
	want("again", notes(), map[string]string{importutil.ReviewInactiveGear: retired})
	if _, err := db.Pool.Exec(ctx, `DELETE FROM workshop_assignment_reviews WHERE user_id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	want("known activity", notes(), map[string]string{importutil.ReviewKnownActivity: recorded, importutil.ReviewInactiveGear: retired})
}
