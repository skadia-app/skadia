package garmin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestGarminActivityTypeKeyStringAndObject(t *testing.T) {
	if got := garminActivityTypeKey("mountain_biking"); got != "mountain_biking" {
		t.Fatalf("string activityType = %q, want mountain_biking", got)
	}
	if got := garminActivityTypeKey(map[string]any{"typeKey": "e_bike_fitness"}); got != "e_bike_fitness" {
		t.Fatalf("object activityType = %q, want e_bike_fitness", got)
	}
	if got := garminActivityTypeKey(nil); got != "" {
		t.Fatalf("null activityType = %q, want empty", got)
	}
}

// reconciled applies the platform sport and returns both sides of the report.
func reconciled(data *model.ActivityData, raw string) (platform, file importer.SportSnapshot, conflict bool) {
	file = importer.SportSnapshotOf(data)
	if report := reportedSport(raw); report != nil {
		report.Apply(data)
		return report.Reported, file, report.ContradictsRecording()
	}
	return
}

func TestListedSportOfFurtherTypes(t *testing.T) {
	for raw, want := range map[string]importer.SportSnapshot{
		"multi_sport": {Sport: "multisport"},
		"badminton":   {Sport: "racket", SubType: "badminton"},
		"ccr_diving":  {Sport: "diving", SubType: "ccr_diving"},
	} {
		if got, ok := ListedSport(raw); !ok || got != want {
			t.Errorf("%s = %+v (%t), want %+v", raw, got, ok, want)
		}
	}
	// The legs in the file name the sports of a multisport activity.
	if reportedSport("multi_sport") != nil {
		t.Error("multisport is reported as the sport of a recording")
	}
}

func TestResolveGarminPlatformSportForSoftballUltimateAndDogPulledSports(t *testing.T) {
	tests := []struct {
		raw       string
		wantSport string
		wantSub   string
	}{
		{raw: "softball", wantSport: "softball"},
		{raw: "ultimate_disc", wantSport: "ultimate"},
		{raw: "canicross", wantSport: "running", wantSub: "canicross"},
		{raw: "skijoring", wantSport: "cross_country_skiing", wantSub: "skijoring"},
		{raw: "skijoring_ws", wantSport: "cross_country_skiing", wantSub: "skijoring"},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			got, ok := resolveGarminPlatformSport(tt.raw)
			if !ok || got.Sport != tt.wantSport || got.SubType != tt.wantSub {
				t.Fatalf("sport = %s/%s (%t), want %s/%s", got.Sport, got.SubType, ok, tt.wantSport, tt.wantSub)
			}
		})
	}
}

func TestReconcileGarminPlatformSport(t *testing.T) {
	t.Run("refines broad cycling subtype without conflict", func(t *testing.T) {
		data := &model.ActivityData{SportType: "cycling"}
		_, _, conflict := reconciled(data, "mountain_biking")
		if conflict {
			t.Fatal("unexpected conflict")
		}
		if data.SportType != "cycling" || data.SubType != "mountain" || data.IsElectric {
			t.Fatalf("data = %s/%s electric=%v, want cycling/mountain electric=false", data.SportType, data.SubType, data.IsElectric)
		}
	})

	t.Run("adds the electric setting the FIT omitted without conflict", func(t *testing.T) {
		data := &model.ActivityData{SportType: "cycling"}
		pSnap, fSnap, conflict := reconciled(data, "e_bike_mountain")
		if conflict {
			t.Fatal("unexpected conflict")
		}
		if data.SportType != "cycling" || data.SubType != "mountain" || !data.IsElectric {
			t.Fatalf("data = %s/%s electric=%v, want cycling/mountain electric=true", data.SportType, data.SubType, data.IsElectric)
		}
		if pSnap.Sport != "cycling" || pSnap.SubType != "mountain" || !pSnap.IsElectric {
			t.Fatalf("platform snapshot = %+v", pSnap)
		}
		if fSnap.Sport != "cycling" || fSnap.SubType != "" || fSnap.IsElectric {
			t.Fatalf("file snapshot = %+v", fSnap)
		}
	})

	t.Run("queues conflict on base sport mismatch and keeps file sport", func(t *testing.T) {
		data := &model.ActivityData{SportType: "cycling", SubType: "road"}
		pSnap, fSnap, conflict := reconciled(data, "hiking")
		if !conflict {
			t.Fatal("conflict missing")
		}
		if data.SportType != "cycling" || data.SubType != "road" {
			t.Fatalf("data = %s/%s, want cycling/road preserved", data.SportType, data.SubType)
		}
		if pSnap.Sport != "hiking" || fSnap.Sport != "cycling" || fSnap.SubType != "road" {
			t.Fatalf("snapshots platform=%+v file=%+v", pSnap, fSnap)
		}
	})

	t.Run("queues conflict on specific subtype mismatch", func(t *testing.T) {
		data := &model.ActivityData{SportType: "cycling", SubType: "road"}
		_, _, conflict := reconciled(data, "mountain_biking")
		if !conflict {
			t.Fatal("conflict missing")
		}
		if data.SubType != "road" {
			t.Fatalf("SubType = %q, want road preserved", data.SubType)
		}
	})

	t.Run("adopts platform sport when file sport is unknown", func(t *testing.T) {
		data := &model.ActivityData{SportType: "unknown"}
		_, _, conflict := reconciled(data, "trail_running")
		if conflict {
			t.Fatal("unexpected conflict")
		}
		if data.SportType != "running" || data.SubType != "trail" {
			t.Fatalf("data = %s/%s, want running/trail", data.SportType, data.SubType)
		}
	})

	t.Run("refines rock climbing to bouldering without spurious generic-group conflict", func(t *testing.T) {
		data := &model.ActivityData{SportType: "rock_climbing"}
		_, _, conflict := reconciled(data, "bouldering")
		if conflict {
			t.Fatal("unexpected conflict")
		}
		if data.SportType != "rock_climbing" || data.SubType != "bouldering" {
			t.Fatalf("data = %s/%s, want rock_climbing/bouldering", data.SportType, data.SubType)
		}
	})

	t.Run("resolves Garmin _v2 activity type suffixes", func(t *testing.T) {
		data := &model.ActivityData{SportType: "unknown"}
		_, _, conflict := reconciled(data, "kayaking_v2")
		if conflict || data.SportType != "kayaking" {
			t.Fatalf("kayaking_v2: conflict=%v sport=%s", conflict, data.SportType)
		}
	})

	t.Run("ignores broad or unmapped platform types", func(t *testing.T) {
		for _, raw := range []string{"other", "uncategorized", "multi_sport", "not_a_real_sport", ""} {
			data := &model.ActivityData{SportType: "cycling"}
			_, _, conflict := reconciled(data, raw)
			if conflict || data.SportType != "cycling" || data.SubType != "" {
				t.Fatalf("raw=%q: conflict=%v data=%s/%s", raw, conflict, data.SportType, data.SubType)
			}
		}
	})
}

func TestGarminPlatformSportContradictions(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		file importer.SportSnapshot
		want bool
	}{
		{"indoor_rowing", importer.SportSnapshot{Sport: "fitness_equipment", SubType: "indoor_rowing", IsIndoor: true}, false},
		{"backcountry_skiing", importer.SportSnapshot{Sport: "alpine_skiing", SubType: "backcountry"}, false},
		{"backcountry_skiing_snowboarding_ws", importer.SportSnapshot{Sport: "snowboarding"}, false},
		{"resort_skiing_snowboarding_ws", importer.SportSnapshot{Sport: "snowboarding"}, false},
		{"resort_skiing_snowboarding_ws", importer.SportSnapshot{Sport: "cycling"}, true},
		{"cycling", importer.SportSnapshot{Sport: "cycling", SubType: "indoor_cycling", IsIndoor: true}, false},
		{"cycling", importer.SportSnapshot{Sport: "cycling", IsElectric: true}, false},
		{"mountain_biking", importer.SportSnapshot{Sport: "cycling"}, false},
		{"mountain_biking", importer.SportSnapshot{Sport: "cycling", SubType: "road"}, true},
		{"hiking", importer.SportSnapshot{Sport: "cycling"}, true},
		{"hiking", importer.SportSnapshot{Sport: "unknown"}, false},
		{"hiking", importer.SportSnapshot{Sport: "multisport"}, false},
		{"tennis", importer.SportSnapshot{Sport: "training"}, false},
		{"running", importer.SportSnapshot{Sport: "training"}, true},
	} {
		report := reportedSport(tc.raw)
		if report == nil {
			t.Errorf("%s names no sport", tc.raw)
			continue
		}
		if got := report.Contradicts(tc.file); got != tc.want {
			t.Errorf("%s against %+v: contradicts = %v, want %v", tc.raw, tc.file, got, tc.want)
		}
	}
}

func TestActivitiesImporterPlatformSportRefinementAndConflictQueue(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	t1 := time.Date(2026, 7, 15, 7, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 7, 16, 7, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 7, 17, 7, 0, 0, 0, time.UTC)

	fit1 := encodeSyntheticSingleActivityFIT(t, t1, typedef.SportCycling, typedef.SubSportGeneric)
	fit2 := encodeSyntheticSingleActivityFIT(t, t2, typedef.SportCycling, typedef.SubSportGeneric)
	fit3 := encodeSyntheticSingleActivityFIT(t, t3, typedef.SportCycling, typedef.SubSportGeneric)

	exportDir := t.TempDir()
	writeZipFiles(t,
		filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip"),
		map[string][]byte{
			"athlete@example.com_810001.fit": fit1,
			"athlete@example.com_810002.fit": fit2,
			"athlete@example.com_810003.fit": fit3,
		},
	)

	summaryPath := filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
		t.Fatalf("mkdir summary dir: %v", err)
	}
	summaryJSON := `[{"summarizedActivitiesExport":[` +
		`{"activityId":940001,"startTimeGmt":` + formatInt64(t1.UnixMilli()) + `,"activityType":"mountain_biking"},` +
		`{"activityId":940002,"startTimeGmt":` + formatInt64(t2.UnixMilli()) + `,"activityType":"e_bike_mountain"},` +
		`{"activityId":940003,"startTimeGmt":` + formatInt64(t3.UnixMilli()) + `,"activityType":"hiking"}` +
		`]}]`
	if err := os.WriteFile(summaryPath, []byte(summaryJSON), 0o644); err != nil {
		t.Fatalf("write summary: %v", err)
	}

	storeDir := t.TempDir()
	ufs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storeDir), nil, "local", storeDir, shadowfs.NewSchemaRenderer(), nil, 50<<20, "", "", "")
	svc := importer.NewService(db, ufs, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)

	imp := &ActivitiesImporter{}
	res, err := imp.Import(ctx, ImportParams{
		Source:        NewDirSource(exportDir),
		UserID:        userID,
		DB:            db,
		ShadowFS:      ufs,
		ImportService: svc,
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Imported != 3 || len(res.Errors) != 0 {
		t.Fatalf("Import = %+v, want imported=3 errors=0", res)
	}

	// 1. Subtype refinement only (cycling -> cycling/mountain), no conflict.
	id1, err := db.GetActivityIDByGarminID(ctx, userID, 940001)
	if err != nil || id1 == "" {
		t.Fatalf("GetActivityIDByGarminID(940001) = %q, %v", id1, err)
	}
	act1, err := db.GetActivity(ctx, id1)
	if err != nil {
		t.Fatalf("GetActivity(1): %v", err)
	}
	if act1.SportType != "cycling" || ptrStringValue(act1.SubType) != "mountain" || act1.SportConflictPending || act1.SportConflictMeta != nil {
		t.Fatalf("act1 = sport:%s/%s pending:%v meta:%+v", act1.SportType, ptrStringValue(act1.SubType), act1.SportConflictPending, act1.SportConflictMeta)
	}

	// 2. The electric setting is added without a question.
	id2, err := db.GetActivityIDByGarminID(ctx, userID, 940002)
	if err != nil || id2 == "" {
		t.Fatalf("GetActivityIDByGarminID(940002) = %q, %v", id2, err)
	}
	act2, err := db.GetActivity(ctx, id2)
	if err != nil {
		t.Fatalf("GetActivity(2): %v", err)
	}
	if act2.SportType != "cycling" || ptrStringValue(act2.SubType) != "mountain" || !act2.IsElectric || act2.SportConflictPending || act2.SportConflictMeta != nil {
		t.Fatalf("act2 = sport:%s/%s electric:%v pending:%v meta:%+v", act2.SportType, ptrStringValue(act2.SubType), act2.IsElectric, act2.SportConflictPending, act2.SportConflictMeta)
	}

	// 3. Base sport mismatch (FIT cycling vs Garmin hiking) queues conflict.
	id3, err := db.GetActivityIDByGarminID(ctx, userID, 940003)
	if err != nil || id3 == "" {
		t.Fatalf("GetActivityIDByGarminID(940003) = %q, %v", id3, err)
	}
	act3, err := db.GetActivity(ctx, id3)
	if err != nil {
		t.Fatalf("GetActivity(3): %v", err)
	}
	if act3.SportType != "cycling" || !act3.SportConflictPending || act3.SportConflictMeta == nil {
		t.Fatalf("act3 = sport:%s pending:%v meta:%+v", act3.SportType, act3.SportConflictPending, act3.SportConflictMeta)
	}
	if act3.SportConflictMeta.PlatformSource != "garmin" || act3.SportConflictMeta.PlatformSport != "hiking" ||
		act3.SportConflictMeta.FileSource != "fit" || act3.SportConflictMeta.FileSport != "cycling" {
		t.Fatalf("act3 SportConflictMeta = %+v", act3.SportConflictMeta)
	}
}

func TestActivitiesImporterPreservesManualAndOtherPlatformSportAndDeduplicatesConflicts(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	// Three distinct activities:
	// 1. Existing Strava-corrected activity (sport_type_is_manual = true, hiking)
	// 2. Existing non-manual Strava activity (sport_type_is_manual = false, hiking, no streams so Garmin FIT is richer)
	// 3. Brand new activity (no existing row)
	t1 := time.Date(2026, 8, 1, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 8, 2, 8, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 8, 3, 8, 0, 0, 0, time.UTC)

	fit1 := encodeSyntheticSingleActivityFIT(t, t1, typedef.SportCycling, typedef.SubSportGeneric)
	fit2 := encodeSyntheticSingleActivityFIT(t, t2, typedef.SportCycling, typedef.SubSportGeneric)
	fit3 := encodeSyntheticSingleActivityFIT(t, t3, typedef.SportCycling, typedef.SubSportGeneric)

	hash1Arr := sha256.Sum256(fit1)
	hash1 := hex.EncodeToString(hash1Arr[:])
	hash2Arr := sha256.Sum256(fit2)
	hash2 := hex.EncodeToString(hash2Arr[:])

	// Seed (a): Strava-corrected sport (manual=true, hiking) matching fit1's hash.
	var manualID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, sport_type_is_manual, started_at, file_hash, strava_activity_id, source)
		VALUES ($1, 'hiking', true, $2, $3, $4, 'Strava')
		RETURNING id::text`,
		userID, t1, hash1, int64(550001),
	).Scan(&manualID); err != nil {
		t.Fatalf("seed manual Strava activity: %v", err)
	}

	// Seed non-manual Strava activity (hiking, not electric) matching fit2's hash.
	// It has zero streams, so Garmin's FIT triggers the richer-stream replacement path too.
	var stravaAutoID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, sport_type_is_manual, started_at, file_hash, strava_activity_id, source)
		VALUES ($1, 'hiking', false, $2, $3, $4, 'Strava')
		RETURNING id::text`,
		userID, t2, hash2, int64(550002),
	).Scan(&stravaAutoID); err != nil {
		t.Fatalf("seed non-manual Strava activity: %v", err)
	}

	exportDir := t.TempDir()
	writeZipFiles(t,
		filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip"),
		map[string][]byte{
			"athlete@example.com_820001.fit": fit1,
			"athlete@example.com_820002.fit": fit2,
			"athlete@example.com_820003.fit": fit3,
		},
	)

	summaryPath := filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
		t.Fatalf("mkdir summary dir: %v", err)
	}
	summaryJSON := `[{"summarizedActivitiesExport":[` +
		`{"activityId":950001,"startTimeGmt":` + formatInt64(t1.UnixMilli()) + `,"activityType":"mountain_biking"},` +
		`{"activityId":950002,"startTimeGmt":` + formatInt64(t2.UnixMilli()) + `,"activityType":"e_bike_mountain"},` +
		`{"activityId":950003,"startTimeGmt":` + formatInt64(t3.UnixMilli()) + `,"activityType":"mountain_biking"}` +
		`]}]`
	if err := os.WriteFile(summaryPath, []byte(summaryJSON), 0o644); err != nil {
		t.Fatalf("write summary: %v", err)
	}

	storeDir := t.TempDir()
	ufs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storeDir), nil, "local", storeDir, shadowfs.NewSchemaRenderer(), nil, 50<<20, "", "", "")
	svc := importer.NewService(db, ufs, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)

	imp := &ActivitiesImporter{}
	runImport := func(strategy importer.ConflictStrategy) *ImportResult {
		t.Helper()
		res, err := imp.Import(ctx, ImportParams{
			Source:        NewDirSource(exportDir),
			UserID:        userID,
			DB:            db,
			ShadowFS:      ufs,
			ImportService: svc,
			Options:       importer.ImportOptions{ConflictStrategy: strategy},
		})
		if err != nil {
			t.Fatalf("Import(%s): %v", strategy, err)
		}
		if len(res.Errors) != 0 {
			t.Fatalf("Import(%s) errors = %v", strategy, res.Errors)
		}
		return res
	}

	countPendingConflicts := func(activityID string) int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM import_queue
			WHERE user_id = $1 AND queue_type = 'sport_conflict'
			  AND status = 'pending' AND metadata->>'activity_id' = $2`,
			userID, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count pending conflicts: %v", err)
		}
		return n
	}

	// First Garmin import (default enrich_missing strategy).
	res1 := runImport(importer.StrategyEnrichMissing)
	if res1.Imported != 1 {
		t.Fatalf("first import Imported = %d, want 1 (only new activity)", res1.Imported)
	}

	// (a) Strava-corrected sport (manual=true) stays hiking. The user has settled it, so nothing is asked.
	actManual, err := db.GetActivity(ctx, manualID)
	if err != nil {
		t.Fatalf("GetActivity(manual): %v", err)
	}
	if actManual.SportType != "hiking" || ptrStringValue(actManual.SubType) != "" || actManual.IsElectric || !actManual.SportTypeIsManual {
		t.Fatalf("manual Strava activity mutated: sport=%s/%s electric=%v manual=%v",
			actManual.SportType, ptrStringValue(actManual.SubType), actManual.IsElectric, actManual.SportTypeIsManual)
	}
	if actManual.SportConflictPending || actManual.SportConflictMeta != nil {
		t.Fatalf("manual Strava activity conflict = pending:%v meta:%+v, want none", actManual.SportConflictPending, actManual.SportConflictMeta)
	}
	if got := countPendingConflicts(manualID); got != 0 {
		t.Fatalf("manual pending conflicts after run 1 = %d, want 0", got)
	}

	// Non-manual Strava activity stays hiking even though Garmin FIT had richer streams;
	// conflict is queued instead of overwriting.
	actStravaAuto, err := db.GetActivity(ctx, stravaAutoID)
	if err != nil {
		t.Fatalf("GetActivity(stravaAuto): %v", err)
	}
	if actStravaAuto.SportType != "hiking" || ptrStringValue(actStravaAuto.SubType) != "" || actStravaAuto.IsElectric {
		t.Fatalf("non-manual Strava activity overwritten: sport=%s/%s electric=%v, want hiking//false",
			actStravaAuto.SportType, ptrStringValue(actStravaAuto.SubType), actStravaAuto.IsElectric)
	}
	if !actStravaAuto.SportConflictPending || actStravaAuto.SportConflictMeta == nil {
		t.Fatalf("non-manual Strava conflict = pending:%v meta:%+v, want pending conflict", actStravaAuto.SportConflictPending, actStravaAuto.SportConflictMeta)
	}
	if actStravaAuto.SportConflictMeta.PlatformSource != "garmin" || actStravaAuto.SportConflictMeta.PlatformSubType != "mountain" ||
		!actStravaAuto.SportConflictMeta.PlatformIsElectric || actStravaAuto.SportConflictMeta.FileSource != "strava" {
		t.Fatalf("non-manual Strava SportConflictMeta = %+v", actStravaAuto.SportConflictMeta)
	}
	if got := countPendingConflicts(stravaAutoID); got != 1 {
		t.Fatalf("non-manual Strava pending conflicts after run 1 = %d, want 1", got)
	}

	// (c) New activity without existing row still gets the refined subtype (cycling/mountain) without conflict.
	newID, err := db.GetActivityIDByGarminID(ctx, userID, 950003)
	if err != nil || newID == "" {
		t.Fatalf("GetActivityIDByGarminID(950003) = %q, %v", newID, err)
	}
	actNew, err := db.GetActivity(ctx, newID)
	if err != nil {
		t.Fatalf("GetActivity(new): %v", err)
	}
	if actNew.SportType != "cycling" || ptrStringValue(actNew.SubType) != "mountain" || actNew.SportConflictPending {
		t.Fatalf("new activity = sport:%s/%s pending:%v, want cycling/mountain pending:false",
			actNew.SportType, ptrStringValue(actNew.SubType), actNew.SportConflictPending)
	}
	if got := countPendingConflicts(newID); got != 0 {
		t.Fatalf("new activity pending conflicts = %d, want 0", got)
	}

	// (b) Running the same Garmin import a second time (both enrich_missing and replace_all):
	// sports stay unchanged and at most one pending conflict exists per activity.
	runImport(importer.StrategyEnrichMissing)
	runImport(importer.StrategyReplaceAll)

	for _, tc := range []struct {
		name      string
		id        string
		wantSport string
		wantSub   string
		wantElec  bool
		wantCount int
	}{
		{"manual Strava", manualID, "hiking", "", false, 0},
		{"non-manual Strava", stravaAutoID, "hiking", "", false, 1},
		{"new Garmin", newID, "cycling", "mountain", false, 0},
	} {
		act, err := db.GetActivity(ctx, tc.id)
		if err != nil {
			t.Fatalf("GetActivity(%s): %v", tc.name, err)
		}
		if act.SportType != tc.wantSport || ptrStringValue(act.SubType) != tc.wantSub || act.IsElectric != tc.wantElec {
			t.Fatalf("%s after repeated imports = %s/%s electric=%v, want %s/%s electric=%v",
				tc.name, act.SportType, ptrStringValue(act.SubType), act.IsElectric, tc.wantSport, tc.wantSub, tc.wantElec)
		}
		if got := countPendingConflicts(tc.id); got != tc.wantCount {
			t.Fatalf("%s pending conflicts after repeated imports = %d, want %d", tc.name, got, tc.wantCount)
		}
	}

	// Once answered, the same report from Garmin Connect is not asked again.
	if _, err := db.ResolveSportConflict(ctx, stravaAutoID, userID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE import_queue SET status = 'resolved', resolved_at = NOW()
		WHERE user_id = $1 AND metadata->>'activity_id' = $2`, userID, stravaAutoID); err != nil {
		t.Fatal(err)
	}
	runImport(importer.StrategyEnrichMissing)
	act, err := db.GetActivity(ctx, stravaAutoID)
	if err != nil {
		t.Fatal(err)
	}
	if n := countPendingConflicts(stravaAutoID); n != 0 || act.SportConflictPending {
		t.Fatalf("answered conflict asked again: %d queued, pending=%v", n, act.SportConflictPending)
	}
}

func TestActivitiesImporterOnlyAddsMissingSportDetails(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()
	start := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	const (
		generic = typedef.SubSportGeneric
		road    = typedef.SubSportRoad
	)
	cases := []struct {
		name          string
		stored        string // sport/subtype
		reference     string // parsed sport/subtype, if not the stored one
		manual        bool
		file          typedef.SubSport // subtype of the recorded ride
		platform      string
		want          string
		wantReference string
		wantModifiers string
		wantQuestion  bool
	}{
		{"other subtype", "cycling/road", "", false, generic, "e_bike_mountain", "cycling/road", "cycling/road", "", true},
		{"missing subtype", "cycling/", "", false, generic, "mountain_biking", "cycling/mountain", "cycling/mountain", "", false},
		{"missing subtype and electric", "cycling/", "", false, generic, "e_bike_mountain", "cycling/mountain", "cycling/mountain", "electric", false},
		{"missing electric", "cycling/mountain", "", false, generic, "e_bike_mountain", "cycling/mountain", "cycling/mountain", "electric", false},
		{"missing indoor", "cycling/", "", false, generic, "indoor_cycling", "cycling/indoor_cycling", "cycling/indoor_cycling", "indoor", false},
		{"missing virtual", "cycling/", "", false, generic, "virtual_ride", "cycling/", "cycling/", "virtual", false},
		{"subtype of the file contradicts", "cycling/", "", false, road, "mountain_biking", "cycling/road", "cycling/road", "", true},
		{"reference of another sport", "cycling/", "hiking/", false, generic, "mountain_biking", "cycling/mountain", "cycling/mountain", "", false},
		{"chosen by the user", "cycling/", "", true, generic, "e_bike_mountain", "cycling/", "cycling/", "", false},
		{"other sport", "hiking/", "", false, generic, "e_bike_mountain", "hiking/", "hiking/", "", true},
		{"unspecified", "generic/", "", false, generic, "mountain_biking", "cycling/mountain", "cycling/mountain", "", false},
		{"unspecified and contradiction", "unknown/", "", false, generic, "hiking", "cycling/", "cycling/", "", true},
	}
	files := map[string][]byte{}
	var summaries []string
	ids := make([]string, len(cases))
	for i, tc := range cases {
		at := start.AddDate(0, 0, i)
		garminID := formatInt64(int64(960001 + i))
		raw := encodeSyntheticSingleActivityFIT(t, at, typedef.SportCycling, tc.file)
		files["athlete@example.com_"+garminID+".fit"] = raw
		summaries = append(summaries, `{"activityId":`+garminID+`,"startTimeGmt":`+formatInt64(at.UnixMilli())+`,"activityType":"`+tc.platform+`"}`)
		if cases[i].reference == "" {
			cases[i].reference = tc.stored
		}
		// The same original proves this is the stored recording. Leave streams
		// absent so the incoming file is richer and replaces the recorded data.
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, sub_type, parsed_sport_type, parsed_sub_type, sport_type_is_manual, started_at, garmin_activity_id, file_hash)
			VALUES ($1, split_part($2, '/', 1), NULLIF(split_part($2, '/', 2), ''), split_part($3, '/', 1), NULLIF(split_part($3, '/', 2), ''), $4, $5, $6, $7) RETURNING id::text`,
			userID, tc.stored, cases[i].reference, tc.manual, at, int64(960001+i), recordingHash(raw)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	writeZipFiles(t, filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip"), files)
	summaryPath := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(summaryPath, []byte(`[{"summarizedActivitiesExport":[`+strings.Join(summaries, ",")+`]}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := importer.NewService(db, nil, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)

	for _, strategy := range []importer.ConflictStrategy{importer.StrategySkip, importer.StrategyEnrichMissing} {
		res, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{
			Source: NewDirSource(dir), UserID: userID, DB: db, ImportService: svc,
			Options: importer.ImportOptions{ConflictStrategy: strategy},
		})
		if err != nil || len(res.Errors) != 0 || res.Imported != 0 || res.Skipped != len(cases) {
			t.Fatalf("%s import = %+v, %v", strategy, res, err)
		}
		var activityCount int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id = $1`, userID).Scan(&activityCount); err != nil || activityCount != len(cases) {
			t.Fatalf("%s activity count = %d, want %d: %v", strategy, activityCount, len(cases), err)
		}
		for i, tc := range cases {
			var stored, parsed, modifiers string
			var question bool
			if err := db.Pool.QueryRow(ctx, `
				SELECT sport_type || '/' || COALESCE(sub_type, ''), parsed_sport_type || '/' || COALESCE(parsed_sub_type, ''),
				       concat_ws(' ', CASE WHEN is_electric THEN 'electric' END, CASE WHEN is_indoor THEN 'indoor' END, CASE WHEN is_virtual THEN 'virtual' END),
				       sport_conflict_pending
				FROM activities WHERE id = $1`, ids[i]).Scan(&stored, &parsed, &modifiers, &question); err != nil {
				t.Fatal(err)
			}
			want := []any{tc.want, tc.wantReference, tc.wantModifiers, tc.wantQuestion}
			if strategy == importer.StrategySkip {
				want = []any{tc.stored, tc.reference, "", false}
			}
			if got := []any{stored, parsed, modifiers, question}; !slices.Equal(got, want) {
				t.Errorf("%s, %s: sport, reference, modifiers, question = %q, want %q", tc.name, strategy, got, want)
			}
		}
	}
}

func TestConcreteGarminSubtypeConflictKeepsRecordedModifiers(t *testing.T) {
	for _, platform := range []string{"e_bike_mountain", "indoor_cycling"} {
		for _, recordedElectric := range []bool{false, true} {
			data := &model.ActivityData{SportType: "cycling", SubType: "road", IsElectric: recordedElectric, IsVirtual: true}
			before := importer.SportSnapshotOf(data)
			report := reportedSport(platform)
			report.Apply(data)
			if report == nil || !report.ContradictsRecording() || importer.SportSnapshotOf(data) != before {
				t.Fatalf("%s changed recorded tuple: before=%+v after=%+v report=%+v", platform, before, importer.SportSnapshotOf(data), report)
			}
		}
	}
}

func TestGarminSubtypeOnlyRecomputesMovingTime(t *testing.T) {
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	data := &model.ActivityData{SportType: "wheelchair_push", FileFormat: "gpx", StartedAt: start, ElapsedTimeS: 30, MovingTimeS: 30,
		Streams: []model.StreamPoint{{Time: start, SpeedMS: new(0.3)}, {Time: start.Add(30 * time.Second), SpeedMS: new(0.3)}},
	}
	report := reportedSport("wheelchair_push_run")
	report.Apply(data)
	if report == nil || data.SubType != "run_speed" || data.MovingTimeS != 0 {
		t.Fatalf("subtype=%s moving=%d report=%+v", data.SubType, data.MovingTimeS, report)
	}
}
