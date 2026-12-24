package importer

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The duplicate enrichment writer fills in a missing subtype, also when it
// keeps the stored sport, but never replaces another one. The moving time
// follows the subtype the activity has in the end.
func TestDuplicateEnrichmentMovingTimeUsesFinalSubtype(t *testing.T) {
	for _, tc := range []struct {
		name, stored string
		preserve     bool
		want         string
		wantMoving   int
	}{
		{"accept sport", "", false, "run_speed", 0},
		{"keep sport and add subtype", "", true, "run_speed", 0},
		{"keep other subtype", "walk_speed", true, "walk_speed", 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newIVEnv(t)
			stored, err := e.db.InsertActivity(e.ctx, e.user, &model.ActivityData{SportType: "wheelchair_push", SubType: tc.stored, FileFormat: "gpx", StartedAt: ivStart, EndedAt: ivStart.Add(30 * time.Second), ElapsedTimeS: 30})
			if err != nil {
				t.Fatal(err)
			}
			incoming := &model.ActivityData{SportType: "wheelchair_push", SubType: "run_speed", FileFormat: "gpx", StartedAt: ivStart, EndedAt: ivStart.Add(30 * time.Second), ElapsedTimeS: 30, MovingTimeS: 30,
				Streams: []model.StreamPoint{{Time: ivStart, SpeedMS: new(0.3)}, {Time: ivStart.Add(30 * time.Second), SpeedMS: new(0.3)}},
			}
			activityutil.RecomputeMovingTimeForSport(incoming, incoming.SportType, incoming.SubType)
			if incoming.MovingTimeS != 0 {
				t.Fatalf("incoming moving=%d", incoming.MovingTimeS)
			}
			if _, err := e.db.EnrichImportedActivity(e.ctx, stored.UserID, stored.ID, incoming, tc.preserve); err != nil {
				t.Fatal(err)
			}
			got, err := e.db.GetActivity(e.ctx, stored.ID)
			if err != nil {
				t.Fatal(err)
			}
			// Zero counts as absent and is not stored.
			moving := 0
			if got.MovingTimeS != nil {
				moving = *got.MovingTimeS
			}
			if got.SportType != "wheelchair_push" || got.SubType == nil || *got.SubType != tc.want || moving != tc.wantMoving {
				t.Fatalf("sport=%s subtype=%v moving=%d, want subtype %s with %d", got.SportType, got.SubType, moving, tc.want, tc.wantMoving)
			}
		})
	}
}

// An enriched activity is not processed again, so its derived data has to
// follow the added sport details right away.
func TestEnrichedSportDetailsReachDerivedData(t *testing.T) {
	e := newIVEnv(t)
	var refreshed []string
	e.svc.ActivityFileRefresher = func(_ context.Context, _, activityID, _ string) { refreshed = append(refreshed, activityID) }
	points := make([]model.StreamPoint, 0, 61)
	for i := range 61 {
		points = append(points, model.StreamPoint{
			Time: ivStart.Add(time.Duration(i*10) * time.Second), Lat: new(ivLat0 + 50*float64(i)/geo.MetersPerDegreeLat), Lng: new(ivLng0),
		})
	}
	ride := func(virtual bool) *model.ActivityData {
		return &model.ActivityData{
			FileFormat: "gpx", FileHash: "sport-details", SportType: "cycling", IsVirtual: virtual, HasGPS: true,
			StartedAt: ivStart, EndedAt: ivStart.Add(10 * time.Minute), ElapsedTimeS: 600, Streams: points,
			TrackPoints: []model.TrackPoint{{Lat: ivLat0, Lng: ivLng0}, {Lat: ivLat0 + 0.001, Lng: ivLng0}},
		}
	}
	meta := ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing, PreserveExistingSport: true}
	outdoor := ride(false)
	first, err := e.svc.ProcessActivity(e.ctx, e.user, outdoor, nil, meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.PostProcess(e.ctx, e.user, first.ActivityID, outdoor, "", "gpx", "ride.gpx"); err != nil {
		t.Fatal(err)
	}
	lines := func() (n int) {
		t.Helper()
		if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM heatmap_lines WHERE activity_id = $1`, first.ActivityID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if lines() == 0 {
		t.Fatal("the outdoor ride has no heatmap lines")
	}
	refreshed = nil

	again, err := e.svc.ProcessActivity(e.ctx, e.user, ride(true), nil, meta)
	if err != nil {
		t.Fatal(err)
	}
	if again.ActivityID != first.ActivityID || again.Status != "enriched" || again.PostProcessRequired {
		t.Fatalf("second import = %+v, want the stored activity enriched", again)
	}
	if n := lines(); n != 0 {
		t.Errorf("the virtual ride has %d heatmap lines, want none", n)
	}
	if !slices.Equal(refreshed, []string{first.ActivityID}) {
		t.Errorf("refreshed files of %v, want %s", refreshed, first.ActivityID)
	}
}

// A correction is stored before the recording is replaced, so its derived data
// has to follow even if the replacement fails.
func TestFailedReplacementStillAppliesTheCorrectedSport(t *testing.T) {
	e := newIVEnv(t)
	var refreshed []string
	e.svc.ActivityFileRefresher = func(_ context.Context, _, activityID, _ string) { refreshed = append(refreshed, activityID) }
	ride := func(name string) *model.ActivityData {
		return &model.ActivityData{
			FileFormat: "gpx", FileHash: "corrected-sport", OriginalName: name, SportType: "cycling",
			StartedAt: ivStart, EndedAt: ivStart.Add(10 * time.Minute), ElapsedTimeS: 600,
		}
	}
	stored, err := e.db.InsertActivity(e.ctx, e.user, ride("ride.gpx"))
	if err != nil {
		t.Fatal(err)
	}
	reported := &PlatformSport{Source: "strava", Reported: SportSnapshot{Sport: "hiking"}, Corrects: true}
	again := ride("not storable\x00.gpx")
	reported.Apply(again)
	if _, err := e.svc.ProcessActivity(e.ctx, e.user, again, nil, ImportMetadata{
		SourcePlatform: "strava", ConflictStrategy: StrategyReplaceAll, PreserveExistingSport: true, PlatformSport: reported,
	}); err == nil {
		t.Fatal("the replacement did not fail")
	}
	got, err := e.db.GetActivity(e.ctx, stored.ID)
	if err != nil || got.SportType != "hiking" {
		t.Fatalf("sport %v, error %v, want hiking", got, err)
	}
	if !slices.Equal(refreshed, []string{stored.ID}) {
		t.Errorf("refreshed files of %v, want %s", refreshed, stored.ID)
	}
}
