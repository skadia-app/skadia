package strava

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type noopWeatherFetcher struct{}

func (noopWeatherFetcher) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}

type noopReverseGeocoder struct{}

func (noopReverseGeocoder) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	return nil, nil
}

func newTestImportService(t *testing.T, db *database.DB) *importer.Service {
	t.Helper()
	svc := importer.NewService(db, nil, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{
		Weather:  noopWeatherFetcher{},
		Geocoder: noopReverseGeocoder{},
	}
	t.Cleanup(svc.Close)
	return svc
}

// buildSyntheticGPX creates a simple west-to-east GPX track from (lat, lngStart)
// to (lat, lngEnd) with n points spaced 10 s apart.
func buildSyntheticGPX(lat, lngStart, lngEnd float64, n int, start time.Time) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="test"><trk><name>Synthetic Ride</name><trkseg>` + "\n")
	for i := range n {
		frac := float64(i) / float64(n-1)
		lng := lngStart + frac*(lngEnd-lngStart)
		ts := start.Add(time.Duration(i*10) * time.Second).UTC().Format(time.RFC3339)
		fmt.Fprintf(&sb, `<trkpt lat="%.6f" lon="%.6f"><ele>500</ele><time>%s</time></trkpt>`+"\n", lat, lng, ts)
	}
	sb.WriteString(`</trkseg></trk></gpx>`)
	return sb.String()
}

func writeTestStravaExport(t *testing.T, activitiesCSV, privacyZonesCSV string, gpxFiles map[string]string) *DirSource {
	t.Helper()
	dir := t.TempDir()
	if activitiesCSV != "" {
		if err := os.WriteFile(filepath.Join(dir, "activities.csv"), []byte(activitiesCSV), 0o644); err != nil {
			t.Fatalf("write activities.csv: %v", err)
		}
	}
	if privacyZonesCSV != "" {
		if err := os.WriteFile(filepath.Join(dir, "privacy_zones.csv"), []byte(privacyZonesCSV), 0o644); err != nil {
			t.Fatalf("write privacy_zones.csv: %v", err)
		}
	}
	for rel, content := range gpxFiles {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return NewDirSource(dir)
}

func seedUnmaskedActivity(t *testing.T, ctx context.Context, svc *importer.Service, userID, title string, start time.Time, lat, lngStart, lngEnd float64) string {
	t.Helper()
	act := &model.ActivityData{
		Title:        title,
		SportType:    "cycling",
		StartedAt:    start,
		ElapsedTimeS: 300,
		HasGPS:       true,
		StartLat:     lat,
		StartLng:     lngStart,
		EndLat:       lat,
		EndLng:       lngEnd,
		TrackPoints: []model.TrackPoint{
			{Lat: lat, Lng: lngStart},
			{Lat: lat, Lng: (lngStart + lngEnd) / 2},
			{Lat: lat, Lng: lngEnd},
		},
	}
	res, err := svc.ProcessActivity(ctx, userID, act, nil, importer.ImportMetadata{
		SourcePlatform:   "strava",
		ConflictStrategy: importer.StrategySkip,
	})
	if err != nil {
		t.Fatalf("ProcessActivity(%s): %v", title, err)
	}
	if err := svc.PostProcess(ctx, userID, res.ActivityID, act, "", "gpx", "seed.gpx", res.Origin()); err != nil {
		t.Fatalf("PostProcess(%s): %v", title, err)
	}
	return res.ActivityID
}

func assertTrackAndHeatmapMasked(t *testing.T, ctx context.Context, db *database.DB, activityID string, lat, startLng, midLng, endLng float64) {
	t.Helper()
	var hasPublic, inStartZone, inEndZone, middleKept bool
	err := db.Pool.QueryRow(ctx, `
		SELECT t.track_public IS NOT NULL AND NOT ST_IsEmpty(t.track_public),
		       COALESCE(ST_DWithin(t.track_public::geography, ST_SetSRID(ST_MakePoint($2, $1), 4326)::geography, 350), false),
		       COALESCE(ST_DWithin(t.track_public::geography, ST_SetSRID(ST_MakePoint($4, $1), 4326)::geography, 350), false),
		       COALESCE(ST_DWithin(t.track_public::geography, ST_SetSRID(ST_MakePoint($3, $1), 4326)::geography, 50), false)
		FROM activity_tracks t
		WHERE t.activity_id = $5`, lat, startLng, midLng, endLng, activityID,
	).Scan(&hasPublic, &inStartZone, &inEndZone, &middleKept)
	if err != nil {
		t.Fatalf("query track_public for %s: %v", activityID, err)
	}
	if !hasPublic {
		t.Fatalf("activity %s: track_public is NULL or empty", activityID)
	}
	if inStartZone || inEndZone {
		t.Fatalf("activity %s: track_public enters privacy zone (start=%v, end=%v)", activityID, inStartZone, inEndZone)
	}
	if !middleKept {
		t.Fatalf("activity %s: track_public lost unmasked middle section", activityID)
	}

	var heatmapRows int
	var heatmapInZone bool
	err = db.Pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COALESCE(BOOL_OR(
		           ST_DWithin(geom::geography, ST_SetSRID(ST_MakePoint($2, $1), 4326)::geography, 350) OR
		           ST_DWithin(geom::geography, ST_SetSRID(ST_MakePoint($3, $1), 4326)::geography, 350)
		       ), false)
		FROM heatmap_lines
		WHERE activity_id = $4`, lat, startLng, endLng, activityID,
	).Scan(&heatmapRows, &heatmapInZone)
	if err != nil {
		t.Fatalf("query heatmap_lines for %s: %v", activityID, err)
	}
	if heatmapRows == 0 {
		t.Fatalf("activity %s: expected heatmap_lines rows, got 0", activityID)
	}
	if heatmapInZone {
		t.Fatalf("activity %s: heatmap_lines still contains segments inside privacy zones", activityID)
	}
}

func TestPrivacyZonesImportRunsBeforeActivitiesAndMasksTracks(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertStravaTestUser(t, db)
	otherUserID := insertStravaTestUser(t, db)
	svc := newTestImportService(t, db)

	start := time.Date(2026, 6, 10, 8, 0, 0, 0, time.UTC)
	// Seed a pre-existing unmasked activity for userID and one for another user.
	existingID := seedUnmaskedActivity(t, ctx, svc, userID, "Pre-existing Ride", start.Add(-24*time.Hour), 46.0, 8.000, 8.030)
	otherID := seedUnmaskedActivity(t, ctx, svc, otherUserID, "Other User Ride", start, 46.0, 8.000, 8.030)

	gpx := buildSyntheticGPX(46.0, 8.000, 8.030, 31, start)
	activitiesCSV := "Aktivitäts-ID,Aktivitätsdatum,Name der Aktivität,Aktivitätsart,Verstrichene Zeit,Distanz,Dateiname\n" +
		"900001,\"10.06.2026, 08:00:00\",Morning Loop,Radfahrt,300,2.3,activities/900001.gpx\n"
	zonesCSV := "Adresse,Radius,Breitengrad & Längengrad\n" +
		"Start Zone,\"0,40 Kilometer\",\"46.000000, 8.000000\"\n" +
		"End Zone,\"0,40 Kilometer\",\"46.000000, 8.030000\"\n"

	src := writeTestStravaExport(t, activitiesCSV, zonesCSV, map[string]string{
		"activities/900001.gpx": gpx,
	})

	// Register activities before privacy_zones AND request ["activities", "privacy_zones"]
	// to verify registry priority runs privacy_zones first.
	reg := NewRegistry()
	reg.Register(&ActivitiesImporter{})
	reg.Register(&PrivacyZonesImporter{})

	var moduleOrder []string
	var zonesExistBeforeFirstActivity bool
	var existingMaskedBeforeFirstActivity bool

	report, err := reg.RunModules(ctx, []string{"activities", "privacy_zones"}, ImportParams{
		Source:        src,
		UserID:        userID,
		DB:            db,
		ImportService: svc,
		Options:       importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
		OnProgress: func(_, _ int, msg string) {
			if strings.HasPrefix(msg, "activities") && !zonesExistBeforeFirstActivity {
				var zCount int
				_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_privacy_zones WHERE user_id = $1`, userID).Scan(&zCount)
				zonesExistBeforeFirstActivity = zCount == 2
				_ = pool.QueryRow(ctx, `SELECT track_public IS NOT NULL FROM activity_tracks WHERE activity_id = $1`, existingID).Scan(&existingMaskedBeforeFirstActivity)
			}
		},
		OnModuleComplete: func(_, _ int, name string) {
			moduleOrder = append(moduleOrder, name)
		},
	})
	if err != nil {
		t.Fatalf("RunModules: %v", err)
	}
	if len(report.Errors) > 0 {
		t.Fatalf("RunModules returned non-fatal errors: %v", report.Errors)
	}

	if len(moduleOrder) != 2 || moduleOrder[0] != "privacy_zones" || moduleOrder[1] != "activities" {
		t.Fatalf("module order = %v, want [privacy_zones activities]", moduleOrder)
	}
	if !zonesExistBeforeFirstActivity {
		t.Fatal("privacy zones were not created before activities module started")
	}
	if !existingMaskedBeforeFirstActivity {
		t.Fatal("pre-existing activity was not masked before activities module started")
	}

	// Both pre-existing and newly imported activities must be masked in track_public and heatmap_lines.
	assertTrackAndHeatmapMasked(t, ctx, db, existingID, 46.0, 8.000, 8.015, 8.030)

	var importedID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM activities WHERE user_id = $1 AND id <> $2`, userID, existingID).Scan(&importedID); err != nil {
		t.Fatalf("find imported activity: %v", err)
	}
	assertTrackAndHeatmapMasked(t, ctx, db, importedID, 46.0, 8.000, 8.015, 8.030)

	// Another user's track must remain untouched (track_public still NULL).
	var otherPublicIsNull bool
	if err := pool.QueryRow(ctx, `SELECT track_public IS NULL FROM activity_tracks WHERE activity_id = $1`, otherID).Scan(&otherPublicIsNull); err != nil {
		t.Fatalf("query other user track_public: %v", err)
	}
	if !otherPublicIsNull {
		t.Fatalf("other user's track_public was modified by userID's privacy zone import")
	}
}

func TestPrivacyZonesDuplicateRetryRepairsUnmaskedTracks(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertStravaTestUser(t, db)
	svc := newTestImportService(t, db)
	start := time.Date(2026, 6, 10, 8, 0, 0, 0, time.UTC)

	activityID := seedUnmaskedActivity(t, ctx, svc, userID, "Existing Ride", start, 46.0, 8.000, 8.030)
	zonesCSV := "Adresse,Radius,Breitengrad & Längengrad\n" +
		"Start Zone,\"0,40 Kilometer\",\"46.000000, 8.000000\"\n" +
		"End Zone,\"0,40 Kilometer\",\"46.000000, 8.030000\"\n"
	src := writeTestStravaExport(t, "", zonesCSV, nil)

	// First import creates the zones and masks the track.
	res1, err := (&PrivacyZonesImporter{}).Import(ctx, ImportParams{Source: src, UserID: userID, DB: db})
	if err != nil || res1.Imported != 2 {
		t.Fatalf("first import = (%+v, %v), want Imported=2", res1, err)
	}
	assertTrackAndHeatmapMasked(t, ctx, db, activityID, 46.0, 8.000, 8.015, 8.030)

	// Simulate an interrupted import with committed zones but a stale track.
	if _, err := pool.Exec(ctx, `UPDATE activity_tracks SET track_public=NULL WHERE activity_id=$1`, activityID); err != nil {
		t.Fatal(err)
	}
	res2, err := (&PrivacyZonesImporter{}).Import(ctx, ImportParams{Source: src, UserID: userID, DB: db})
	if err != nil {
		t.Fatalf("retry PrivacyZonesImporter.Import: %v", err)
	}
	if res2.Imported != 0 || res2.Skipped != 2 {
		t.Fatalf("retry result = %+v, want Imported=0 Skipped=2", res2)
	}
	assertTrackAndHeatmapMasked(t, ctx, db, activityID, 46.0, 8.000, 8.015, 8.030)
}

func TestPrivacyZonesRecomputeFailureAbortsRunModules(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertStravaTestUser(t, db)
	svc := newTestImportService(t, db)
	start := time.Date(2026, 6, 10, 8, 0, 0, 0, time.UTC)

	seedID := seedUnmaskedActivity(t, ctx, svc, userID, "Existing Ride", start.Add(-time.Hour), 46.0, 8.000, 8.030)

	gpx := buildSyntheticGPX(46.0, 8.000, 8.030, 11, start)
	activitiesCSV := "Aktivitäts-ID,Aktivitätsdatum,Name der Aktivität,Aktivitätsart,Verstrichene Zeit,Distanz,Dateiname\n" +
		"900099,\"10.06.2026, 08:00:00\",Should Not Import,Radfahrt,100,2.3,activities/900099.gpx\n"
	zonesCSV := "Adresse,Radius,Breitengrad & Längengrad\n" +
		"Start Zone,\"0,40 Kilometer\",\"46.000000, 8.000000\"\n"
	src := writeTestStravaExport(t, activitiesCSV, zonesCSV, map[string]string{
		"activities/900099.gpx": gpx,
	})

	// Force RecomputeAllTrackPublic's UPDATE on activity_tracks to fail.
	fn := "fail_track_public_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	_, err := pool.Exec(ctx, `
		CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'simulated track_public recompute failure';
		END;
		$$;
		CREATE TRIGGER `+fn+` BEFORE UPDATE OF track_public ON activity_tracks
		FOR EACH ROW WHEN (NEW.activity_id='`+seedID+`'::uuid) EXECUTE FUNCTION `+fn+`();`)
	if err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON activity_tracks; DROP FUNCTION IF EXISTS `+fn+`();`); err != nil {
			t.Error(err)
		}
	})

	reg := NewRegistry()
	reg.Register(&PrivacyZonesImporter{})
	reg.Register(&ActivitiesImporter{})

	_, runErr := reg.RunModules(ctx, []string{"privacy_zones", "activities"}, ImportParams{
		Source:        src,
		UserID:        userID,
		DB:            db,
		ImportService: svc,
		Options:       importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
	})
	if !errors.Is(runErr, importutil.ErrFatalImport) {
		t.Fatalf("RunModules error = %v, want wrapped importutil.ErrFatalImport", runErr)
	}

	// Activities must not have run after privacy_zones recompute failed.
	var count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activities WHERE user_id = $1`, userID).Scan(&count); err != nil {
		t.Fatalf("count activities: %v", err)
	}
	if count != 1 {
		t.Fatalf("activities count = %d, want 1 (only pre-existing; new activity must not import after fatal zone failure)", count)
	}
}

func TestPrivacyZonesInsertAndPointFailure(t *testing.T) {
	for _, table := range []string{"user_privacy_zones", "heatmap_points"} {
		t.Run(table, func(t *testing.T) {
			pool := testdb.Open(t)
			db := &database.DB{Pool: pool}
			ctx := t.Context()
			uid := insertStravaTestUser(t, db)
			svc := newTestImportService(t, db)
			id := seedUnmaskedActivity(t, ctx, svc, uid, "Sample", time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), 46, 8, 8.03)
			first := "Adresse,Radius,Breitengrad & Längengrad\nFirst,0.40 km,\"46,8\"\n"
			src := writeTestStravaExport(t, "", first, nil)
			params := ImportParams{Source: src, DB: db, UserID: uid}
			if _, err := (&PrivacyZonesImporter{}).Import(ctx, params); err != nil {
				t.Fatal(err)
			}
			params.Source = writeTestStravaExport(t, "", first+"Second,0.25 mi,\"46,8.03\"\nThird,0.10 km,\"45,8.2\"\n", nil)
			fn := "fail_zone_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
			condition := "NEW.user_id='" + uid + "'::uuid"
			if table == "heatmap_points" {
				condition += " AND NEW.activity_id='" + id + "'::uuid"
			} else {
				condition += " AND NEW.name='Third'"
			}
			if _, err := pool.Exec(ctx, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic secret'; END; $$;
 CREATE TRIGGER `+fn+` BEFORE INSERT ON `+table+` FOR EACH ROW WHEN (`+condition+`) EXECUTE FUNCTION `+fn+`();`); err != nil {
				t.Fatal(err)
			}
			drop := func() {
				if _, err := pool.Exec(context.Background(), "DROP TRIGGER IF EXISTS "+fn+" ON "+table+"; DROP FUNCTION IF EXISTS "+fn+"()"); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(drop)
			reg := NewRegistry()
			reg.Register(&PrivacyZonesImporter{})
			report, err := reg.RunModules(ctx, []string{"privacy_zones"}, params)
			diagnostics := report.Errors
			if !errors.Is(err, importutil.ErrFatalImport) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
				len(diagnostics) != 1 || diagnostics[0] != "privacy_zones: database error" || strings.Contains(err.Error(), "synthetic secret") {
				t.Fatalf("diagnostics=%v err=%v", diagnostics, err)
			}
			if table == "user_privacy_zones" {
				var count int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM user_privacy_zones WHERE user_id=$1`, uid).Scan(&count); err != nil || count != 1 {
					t.Fatalf("batch rollback left %d zones, want one preexisting zone, err=%v", count, err)
				}
			}
			drop()
			res, err := (&PrivacyZonesImporter{}).Import(ctx, params)
			if err != nil || (table == "heatmap_points" && res.Imported != 0) || (table == "user_privacy_zones" && res.Imported != 2) {
				t.Fatalf("retry=%+v err=%v", res, err)
			}
			assertTrackAndHeatmapMasked(t, ctx, db, id, 46, 8, 8.015, 8.03)
			var count int
			var masked bool
			if err := pool.QueryRow(ctx, `SELECT count(*),bool_and(NOT ST_DWithin(geom::geography,ST_SetSRID(ST_Point(8.03,46),4326)::geography,350))
 FROM heatmap_points WHERE user_id=$1 AND activity_id=$2`, uid, id).Scan(&count, &masked); err != nil || count == 0 || !masked {
				t.Fatalf("points=%d masked=%t err=%v", count, masked, err)
			}
		})
	}
}
