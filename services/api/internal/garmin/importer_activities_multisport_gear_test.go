package garmin

import (
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGarminGPXGearAssignments(t *testing.T) {
	const bikeUUID = "ef12a001-16a1-4180-b5ef-d9bb4e64c0a1"
	const bikeLink = `"1001":[{"activityId":5400001,"gearPk":1001}]`
	const shoesLink = `"1002":[{"activityId":5400001,"gearPk":1002}]`
	const malformedLink = `"1001":[{"gearPk":1001}]`

	for _, tc := range []struct {
		name, sport, links string
		wantBike           bool
		wantUnavailable    bool
		reimport           bool
	}{
		{name: "multisport with single link", sport: "multisport", links: bikeLink, reimport: true},
		{name: "multisport with multiple links", sport: "multisport", links: bikeLink + "," + shoesLink},
		{name: "multisport with malformed link", sport: "multisport", links: malformedLink},
		{name: "cycling with single link", sport: "cycling", links: bikeLink, wantBike: true},
		{name: "cycling with malformed link", sport: "cycling", links: malformedLink, wantUnavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, userID := garminGearTestDB(t)
			svc := importer.NewService(db, nil, nil)
			t.Cleanup(svc.Close)

			start := time.Date(2026, 8, 24, 9, 0, 0, 0, time.UTC)
			dir := t.TempDir()
			writeGarminActivitiesZip(t, dir, map[string][]byte{
				"athlete@example.com_9950001_recording.gpx": []byte(fmt.Sprintf(`<?xml version="1.0"?>
<gpx version="1.1" creator="Synthetic Garmin" xmlns="http://www.topografix.com/GPX/1/1">
  <trk><type>%s</type><trkseg>
    <trkpt lat="12.012" lon="24.012"><time>%s</time></trkpt>
    <trkpt lat="12.013" lon="24.013"><time>%s</time></trkpt>
  </trkseg></trk>
</gpx>`, tc.sport, start.Format(time.RFC3339), start.Add(time.Minute).Format(time.RFC3339))),
			})
			writeGarminFitnessFile(t, dir, "athlete_summarizedActivities.json", fmt.Sprintf(
				`[{"summarizedActivitiesExport":[{"activityId":5400001,"startTimeGmt":%d}]}]`, start.UnixMilli()))
			writeGarminFitnessFile(t, dir, "athlete_gear.json", fmt.Sprintf(`[{
  "gearDTOS":[
    {"gearPk":1001,"uuid":%q,"gearTypeName":"Bike","gearStatusName":"active","customMakeModel":"Test bike"},
    {"gearPk":1002,"uuid":"ef12a002-16a1-4180-b5ef-d9bb4e64c0a2","gearTypeName":"Shoes","gearStatusName":"active","customMakeModel":"Test shoes"}
  ],
  "gearActivityDTOs":{%s}
}]`, bikeUUID, tc.links))

			params := ImportParams{DB: db, UserID: userID, Source: NewDirSource(dir), ImportService: svc}
			if res, err := (&GearImporter{}).Import(ctx, params); err != nil || res.Imported != 2 {
				t.Fatalf("GearImporter.Import = %+v, %v; want two gear items", res, err)
			}
			act := &ActivitiesImporter{}
			if res, err := act.Import(ctx, params); err != nil || res.Imported != 1 || len(res.Errors) != 0 {
				t.Fatalf("ActivitiesImporter.Import = %+v, %v; want one activity, no errors", res, err)
			}
			id, err := db.GetActivityIDByGarminID(ctx, userID, 5400001)
			if err != nil {
				t.Fatalf("get activity: %v", err)
			}
			var sport string
			var hasTrack, unavailable bool
			if err := db.Pool.QueryRow(ctx, `SELECT sport_type, coalesce(distance_m,0)>0,
				'gear'=ANY(rule_unavailable_sources) FROM activities WHERE user_id=$1 AND id=$2`,
				userID, id).Scan(&sport, &hasTrack, &unavailable); err != nil {
				t.Fatalf("read activity: %v", err)
			}
			if sport != tc.sport || !hasTrack || unavailable != tc.wantUnavailable {
				t.Errorf("activity = %s, has distance %v, gear source unavailable %v; want %s, true, %v",
					sport, hasTrack, unavailable, tc.sport, tc.wantUnavailable)
			}

			assertPrimaryGear := func(wantID string) {
				t.Helper()
				assigned, err := db.ListActivityGearAssignments(ctx, userID, id)
				if err != nil {
					t.Fatalf("list gear assignments: %v", err)
				}
				if wantID == "" {
					if len(assigned) != 0 {
						t.Fatalf("gear assignments = %#v; want none", assigned)
					}
				} else if len(assigned) != 1 || assigned[0].GearID != wantID || assigned[0].RoleKey != "primary" {
					t.Fatalf("gear assignments = %#v; want only primary %s", assigned, wantID)
				}
			}
			var wantGearID string
			var wantUsage int64
			if tc.wantBike {
				wantGearID, err = db.FindGearIDByGarminID(ctx, userID, bikeUUID)
				if err != nil || wantGearID == "" {
					t.Fatalf("find imported bike: %q, %v", wantGearID, err)
				}
				wantUsage = 1
			}
			assertPrimaryGear(wantGearID)
			var usage int64
			if err := db.Pool.QueryRow(ctx, `SELECT coalesce(sum(total_activities),0) FROM gear WHERE user_id=$1`,
				userID).Scan(&usage); err != nil || usage != wantUsage {
				t.Fatalf("activity usage = %d, %v; want %d", usage, err, wantUsage)
			}

			if tc.reimport {
				bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Manually assigned bike", Type: "bike"})
				if err != nil {
					t.Fatalf("create manual gear: %v", err)
				}
				if _, err := db.SetActivityPrimaryGear(ctx, userID, id, bike.ID); err != nil {
					t.Fatalf("assign manual gear: %v", err)
				}
				if res, err := act.Import(ctx, params); err != nil || res.Imported != 0 || len(res.Errors) != 0 {
					t.Fatalf("re-import = %+v, %v; want no new activities or errors", res, err)
				}
				assertPrimaryGear(bike.ID)
			}
		})
	}
}
