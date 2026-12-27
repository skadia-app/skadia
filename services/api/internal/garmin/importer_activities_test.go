package garmin

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestLoadActivitySummaryIndexShards(t *testing.T) {
	dir := t.TempDir()
	fitness := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness")
	if err := os.MkdirAll(fitness, 0755); err != nil {
		t.Fatal(err)
	}
	shards := map[string]string{
		"a_summarizedActivities.json": `[{"summarizedActivitiesExport":[
   {"activityId":101,"startTimeGmt":1700000000123},
   {"activityId":102,"startTimeGmt":1700000001123},
   {"activityId":103,"startTimeGmt":1700000001987},
   {"activityId":104,"startTimeGmt":1700000002123},
   {"activityId":0,"startTimeGmt":1700000003123},
   {"activityId":105,"startTimeGmt":0}]}]`,
		"b_summarizedActivities.json": `[{"summarizedActivitiesExport":[
   {"activityId":106,"startTimeGmt":1700000001123},
   {"activityId":107,"startTimeGmt":1700000002123},
   {"activityId":108,"startTimeGmt":1700000004123}]},
   {"summarizedActivitiesExport":[{"activityId":109,"startTimeGmt":1700000004987}]}]`,
	}
	for name, body := range shards {
		if err := os.WriteFile(filepath.Join(fitness, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := map[int64]int64{1700000000: 101, 1700000001: 0, 1700000002: 0, 1700000004: 0}
	wantShared := map[int64][]int64{1700000001: {102, 103, 106}, 1700000002: {104, 107}, 1700000004: {108, 109}}
	src := NewDirSource(dir)
	index := loadActivitySummaryIndex(src, &ImportResult{})
	got, complete := index.byStartTime, index.complete
	if !complete || !reflect.DeepEqual(got, want) {
		t.Fatalf("map = %v, complete = %v; want %v, true", got, complete, want)
	}
	if !reflect.DeepEqual(index.sharedStart, wantShared) {
		t.Fatalf("shared start times = %v, want %v", index.sharedStart, wantShared)
	}
	for ts, id := range want {
		if resolved := resolveGarminActivityID(got, time.Unix(ts, 800000000)); resolved != id {
			t.Errorf("resolved %d = %d, want %d", ts, resolved, id)
		}
	}
	if resolved := resolveGarminActivityID(got, time.Unix(1700000003, 0)); resolved != 0 {
		t.Errorf("missing entry resolved to %d", resolved)
	}
	if err := os.WriteFile(filepath.Join(fitness, "c_summarizedActivities.json"), []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	index = loadActivitySummaryIndex(src, &ImportResult{})
	got, complete = index.byStartTime, index.complete
	if complete || !reflect.DeepEqual(got, want) {
		t.Fatalf("partial map = %v, complete = %v; want %v, false", got, complete, want)
	}
}

func TestLoadActivitySummaryIndexMissing(t *testing.T) {
	index := loadActivitySummaryIndex(NewDirSource(t.TempDir()), &ImportResult{})
	got := index.byStartTime
	if len(got) != 0 || !index.complete {
		t.Fatalf("map = %v, complete = %v; want none, true", got, index.complete)
	}
	if resolved := resolveGarminActivityID(got, time.Unix(1700000000, 0)); resolved != 0 {
		t.Errorf("empty map resolved to %d", resolved)
	}
}

func writeGarminSummarizedFixture(t *testing.T, content string) *DirSource {
	t.Helper()
	dir := t.TempDir()
	rel := filepath.Join("DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir fixture dir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write summarizedActivities fixture: %v", err)
	}
	return NewDirSource(dir)
}

func TestLoadActivitySummaryIndexExcludesChildrenAndResolvesNearestWithin60s(t *testing.T) {
	baseTS := int64(1720000000)
	src := writeGarminSummarizedFixture(t, `[{
		"summarizedActivitiesExport": [
			{"activityId": 910001, "startTimeGmt": 1720000000000},
			{"activityId": 910002, "parentId": 910001, "startTimeGmt": 1720000000000},
			{"activityId": 910003, "parentId": 910001, "startTimeGmt": 1720001800000},
			{"activityId": 910004, "startTimeGmt": 1720005000000},
			{"activityId": 910005, "startTimeGmt": 1720010000000},
			{"activityId": 910006, "startTimeGmt": 1720010000000},
			{"activityId": 910007, "startTimeGmt": 1720020000000},
			{"activityId": 910008, "startTimeGmt": 1720020020000}
		]
	}]`)

	index := loadActivitySummaryIndex(src, &ImportResult{})
	if !index.complete {
		t.Fatal("complete = false, want true")
	}
	idMap := index.byStartTime

	// Multisport parent must not collide with its child leg sharing the same start second.
	if got := resolveGarminActivityID(idMap, time.Unix(baseTS, 0)); got != 910001 {
		t.Fatalf("multisport parent exact match = %d, want 910001", got)
	}
	// Second child leg timestamp must not be present in the map.
	if got := resolveGarminActivityID(idMap, time.Unix(baseTS+1800, 0)); got != 0 {
		t.Fatalf("child leg timestamp resolved to %d, want 0", got)
	}

	// Unique nearest matches within ±60s (before and after, including boundary).
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000+42, 0)); got != 910004 {
		t.Fatalf("offset +42s = %d, want 910004", got)
	}
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000-60, 0)); got != 910004 {
		t.Fatalf("offset -60s = %d, want 910004", got)
	}
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000+60, 0)); got != 910004 {
		t.Fatalf("offset +60s = %d, want 910004", got)
	}
	// Outside ±60s window must not match.
	if got := resolveGarminActivityID(idMap, time.Unix(1720005000+61, 0)); got != 0 {
		t.Fatalf("offset +61s = %d, want 0", got)
	}

	// Ambiguous exact bucket (two top-level activities at the same second) stays 0.
	if got := resolveGarminActivityID(idMap, time.Unix(1720010000, 0)); got != 0 {
		t.Fatalf("ambiguous exact match = %d, want 0", got)
	}
	// Nearest match pointing to an ambiguous bucket must also stay 0.
	if got := resolveGarminActivityID(idMap, time.Unix(1720010000+5, 0)); got != 0 {
		t.Fatalf("nearest match to ambiguous bucket = %d, want 0", got)
	}

	// Equidistant neighbors (+10s and -10s) are ambiguous and must return 0.
	if got := resolveGarminActivityID(idMap, time.Unix(1720020010, 0)); got != 0 {
		t.Fatalf("equidistant tie = %d, want 0", got)
	}
	// Strictly closer neighbor within ±60s resolves uniquely.
	if got := resolveGarminActivityID(idMap, time.Unix(1720020004, 0)); got != 910007 {
		t.Fatalf("unique closer neighbor = %d, want 910007", got)
	}
	if got := resolveGarminActivityID(idMap, time.Unix(1720020017, 0)); got != 910008 {
		t.Fatalf("unique closer neighbor (second) = %d, want 910008", got)
	}
}

type noopWeatherFetcher struct{}

func (noopWeatherFetcher) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}

type noopReverseGeocoder struct{}

func (noopReverseGeocoder) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	return nil, nil
}

type countingShadowFS struct {
	shadowfs.ShadowFS
	activityPuts int
}

func (c *countingShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	if entry.FileType == "activity" {
		c.activityPuts++
	}
	return c.ShadowFS.Put(ctx, entry, data)
}

func encodeSyntheticMultisportFIT(t *testing.T, t0 time.Time) []byte {
	t.Helper()

	s1 := mesgdef.NewSession(nil)
	s1.Sport = typedef.SportCycling
	s1.StartTime = t0
	s1.Timestamp = t0.Add(120 * time.Second)
	s1.TotalElapsedTime = 120_000
	s1.TotalTimerTime = 120_000
	s1.TotalDistance = 100_000 // 1000 m

	s2 := mesgdef.NewSession(nil)
	s2.Sport = typedef.SportRunning
	s2.StartTime = t0.Add(180 * time.Second)
	s2.Timestamp = t0.Add(300 * time.Second)
	s2.TotalElapsedTime = 120_000
	s2.TotalTimerTime = 120_000
	s2.TotalDistance = 50_000 // 500 m

	makeRec := func(at time.Time, dist uint32) proto.Message {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = at
		r.Distance = dist
		return r.ToMesg(nil)
	}

	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.FileActivity, t0),
		makeRec(t0, 0),
		makeRec(t0.Add(60*time.Second), 50_000),
		makeRec(t0.Add(120*time.Second), 100_000),
		s1.ToMesg(nil),
		makeRec(t0.Add(180*time.Second), 0),
		makeRec(t0.Add(240*time.Second), 25_000),
		makeRec(t0.Add(300*time.Second), 50_000),
		s2.ToMesg(nil),
	})
	if err != nil {
		t.Fatalf("encodeSyntheticFIT multisport: %v", err)
	}
	return raw
}

func writeZipFiles(t *testing.T, zipPath string, entries map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		t.Fatalf("mkdir zip dir: %v", err)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close zip file: %v", err)
	}
}

func TestActivitiesImporterMultisportDateFilterGearAndDeferredShadowFS(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	t0 := time.Date(2026, 6, 15, 8, 0, 0, 0, time.UTC)
	t0Ms := t0.UnixMilli()
	leg2Ms := t0.Add(180 * time.Second).UnixMilli()

	bike, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Multi Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear bike: %v", err)
	}
	if err := db.SetGearGarminID(ctx, bike.ID, "1111aaaa-1111-1111-1111-111111111111"); err != nil {
		t.Fatalf("SetGearGarminID bike: %v", err)
	}
	shoes, err := db.CreateGear(ctx, userID, &model.GearCreate{Name: "Multi Shoes", Type: "running_shoes"})
	if err != nil {
		t.Fatalf("CreateGear shoes: %v", err)
	}
	if err := db.SetGearGarminID(ctx, shoes.ID, "2222bbbb-2222-2222-2222-222222222222"); err != nil {
		t.Fatalf("SetGearGarminID shoes: %v", err)
	}

	exportDir := t.TempDir()
	msFIT := encodeSyntheticMultisportFIT(t, t0)
	writeZipFiles(t,
		filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip"),
		map[string][]byte{"athlete@example.com_800001.fit": msFIT},
	)

	summaryPath := filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
		t.Fatalf("mkdir fitness: %v", err)
	}
	summaryJSON := `[{"summarizedActivitiesExport":[` +
		`{"activityId":920001,"startTimeGmt":` + formatInt64(t0Ms) + `},` +
		`{"activityId":920002,"parentId":920001,"startTimeGmt":` + formatInt64(t0Ms) + `},` +
		`{"activityId":920003,"parentId":920001,"startTimeGmt":` + formatInt64(leg2Ms) + `}` +
		`]}]`
	if err := os.WriteFile(summaryPath, []byte(summaryJSON), 0o644); err != nil {
		t.Fatalf("write summary: %v", err)
	}
	gearJSON := `[{
		"gearDTOS": [
			{"gearPk": 401, "uuid": "1111aaaa-1111-1111-1111-111111111111", "gearTypeName": "Bike", "gearStatusName": "active", "customMakeModel": "Multi Bike"},
			{"gearPk": 402, "uuid": "2222bbbb-2222-2222-2222-222222222222", "gearTypeName": "Running Shoes", "gearStatusName": "active", "customMakeModel": "Multi Shoes"}
		],
		"gearActivityDTOs": {
			"401": [{"activityId": 920002, "gearPk": 401}],
			"402": [{"activityId": 920003, "gearPk": 402}]
		}
	}]`
	if err := os.WriteFile(filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_gear.json"), []byte(gearJSON), 0o644); err != nil {
		t.Fatalf("write gear: %v", err)
	}

	storeDir := t.TempDir()
	ufs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storeDir), nil, "local", storeDir, shadowfs.NewSchemaRenderer(), nil, 1, 50<<20, "", "", "")
	fs := &countingShadowFS{ShadowFS: ufs}
	svc := importer.NewService(db, fs, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)

	imp := &ActivitiesImporter{}

	// 1. DateFrom after the multisport start must skip before ShadowFS.Put.
	afterStart := t0.Add(time.Hour)
	resFiltered, err := imp.Import(ctx, ImportParams{
		Source:        NewDirSource(exportDir),
		UserID:        userID,
		DB:            db,
		ShadowFS:      fs,
		ImportService: svc,
		Options:       importer.ImportOptions{DateFrom: &afterStart},
	})
	if err != nil {
		t.Fatalf("date-filtered Import: %v", err)
	}
	if resFiltered.Imported != 0 || resFiltered.Skipped != 1 || len(resFiltered.Errors) != 0 {
		t.Fatalf("date-filtered result = %+v, want imported=0 skipped=1 errors=0", resFiltered)
	}
	if fs.activityPuts != 0 {
		t.Fatalf("activityPuts after date filter = %d, want 0", fs.activityPuts)
	}

	// 2. Full import stores the original once and links per-leg gear.
	resFirst, err := imp.Import(ctx, ImportParams{
		Source:        NewDirSource(exportDir),
		UserID:        userID,
		DB:            db,
		ShadowFS:      fs,
		ImportService: svc,
		Options:       importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
	})
	if err != nil {
		t.Fatalf("first Import: %v", err)
	}
	if resFirst.Imported != 2 || len(resFirst.Errors) != 0 {
		t.Fatalf("first import = %+v, want imported=2 errors=0", resFirst)
	}
	if fs.activityPuts != 1 {
		t.Fatalf("activityPuts after first import = %d, want 1", fs.activityPuts)
	}

	parentID, err := db.GetActivityIDByGarminID(ctx, userID, 920001)
	if err != nil || parentID == "" {
		t.Fatalf("GetActivityIDByGarminID(920001) = %q, %v", parentID, err)
	}
	children, err := db.GetChildActivities(ctx, parentID)
	if err != nil || len(children) != 2 {
		t.Fatalf("GetChildActivities = %d, %v", len(children), err)
	}
	leg0, err := db.GetActivity(ctx, children[0].ID)
	if err != nil {
		t.Fatalf("GetActivity leg0: %v", err)
	}
	leg1, err := db.GetActivity(ctx, children[1].ID)
	if err != nil {
		t.Fatalf("GetActivity leg1: %v", err)
	}
	if leg0.GearID == nil || *leg0.GearID != bike.ID {
		t.Fatalf("cycling leg GearID = %v, want %q", leg0.GearID, bike.ID)
	}
	if leg1.GearID == nil || *leg1.GearID != shoes.ID {
		t.Fatalf("running leg GearID = %v, want %q", leg1.GearID, shoes.ID)
	}

	// 3. Re-importing the exact duplicate must NOT call ShadowFS.Put again.
	resDup, err := imp.Import(ctx, ImportParams{
		Source:        NewDirSource(exportDir),
		UserID:        userID,
		DB:            db,
		ShadowFS:      fs,
		ImportService: svc,
		Options:       importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
	})
	if err != nil {
		t.Fatalf("duplicate Import: %v", err)
	}
	if resDup.Imported != 0 || resDup.Skipped != 1 || len(resDup.Errors) != 0 {
		t.Fatalf("duplicate import = %+v, want imported=0 skipped=1 errors=0", resDup)
	}
	if fs.activityPuts != 1 {
		t.Fatalf("activityPuts after duplicate import = %d, want 1", fs.activityPuts)
	}

	// 4. Neither does replacing everything with the same file. Legs without
	// gear get theirs back.
	if _, err := db.Pool.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE activity_id = $1`, leg1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM activity_gear_removals WHERE activity_id = $1`, leg1.ID); err != nil {
		t.Fatal(err)
	}
	for _, strategy := range []importer.ConflictStrategy{importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
		res, err := imp.Import(ctx, ImportParams{
			Source: NewDirSource(exportDir), UserID: userID, DB: db, ShadowFS: fs, ImportService: svc,
			Options: importer.ImportOptions{ConflictStrategy: strategy},
		})
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("%s import = %+v, %v", strategy, res, err)
		}
		if fs.activityPuts != 1 {
			t.Fatalf("activityPuts after %s = %d, want 1", strategy, fs.activityPuts)
		}
		leg, err := db.GetActivity(ctx, leg1.ID)
		if err != nil {
			t.Fatal(err)
		}
		if leg.GearID == nil || *leg.GearID != shoes.ID {
			t.Fatalf("running leg GearID after %s = %v, want %q", strategy, leg.GearID, shoes.ID)
		}
	}
}

func TestActivitiesImporterKeepsRecordingsOfTwoDevicesApart(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	const garminID = int64(930001)

	importFiles := func(files map[string][]byte) *ImportResult {
		t.Helper()
		dir := t.TempDir()
		writeZipFiles(t, filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip"), files)
		summaryPath := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
		if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
			t.Fatal(err)
		}
		summary := `[{"summarizedActivitiesExport":[{"activityId":` + formatInt64(garminID) + `,"startTimeGmt":` + formatInt64(start.UnixMilli()) + `}]}]`
		if err := os.WriteFile(summaryPath, []byte(summary), 0o644); err != nil {
			t.Fatal(err)
		}
		svc := importer.NewService(db, nil, nil)
		svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
		t.Cleanup(svc.Close)
		res, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{Source: NewDirSource(dir), UserID: userID, DB: db, ImportService: svc})
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("import = %+v, %v", res, err)
		}
		return res
	}
	linked := func() (startedAt time.Time) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `SELECT started_at FROM activities WHERE user_id = $1 AND garmin_activity_id = $2`, userID, garminID).Scan(&startedAt); err != nil {
			t.Fatal(err)
		}
		return startedAt
	}

	nearby := encodeSyntheticSingleActivityFIT(t, start.Add(30*time.Second), typedef.SportCycling, typedef.SubSportGeneric)
	exact := encodeSyntheticSingleActivityFIT(t, start, typedef.SportCycling, typedef.SubSportGeneric)
	if res := importFiles(map[string][]byte{"a_1.fit": nearby, "b_2.fit": exact}); res.Imported != 2 {
		t.Fatalf("imported = %d, want both recordings", res.Imported)
	}
	if got := linked(); !got.Equal(start) {
		t.Errorf("ID linked to the recording from %v, want the exact match", got)
	}

	// A single recording nearby still gets the ID.
	if _, err := db.Pool.Exec(ctx, `DELETE FROM activities WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	importFiles(map[string][]byte{"a_1.fit": nearby})
	if got := linked(); !got.Equal(start.Add(30 * time.Second)) {
		t.Errorf("ID linked to the recording from %v, want the nearby one", got)
	}
	// The recording of the other device stays separate in a later export.
	if res := importFiles(map[string][]byte{"a_1.fit": nearby, "b_2.fit": exact}); res.Imported != 1 || res.Skipped != 1 {
		t.Errorf("later import = %+v, want the second recording added", res)
	}
}

func TestMatchGarminLegsAssignsEachIDOnce(t *testing.T) {
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	legs := func(offsets ...int) (out []*model.ActivityData) {
		for _, offset := range offsets {
			out = append(out, &model.ActivityData{StartedAt: start.Add(time.Duration(offset) * time.Second)})
		}
		return out
	}
	ids := map[int64]int64{start.Unix(): 1, start.Unix() + 640: 3}
	for _, tc := range []struct {
		offsets []int
		want    []int64
	}{
		{[]int{0, 640}, []int64{1, 3}},
		{[]int{0, 600, 640}, []int64{1, 0, 3}}, // transition without an entry of its own
		{[]int{2, 645}, []int64{1, 3}},
		{[]int{0, 620, 660}, []int64{1, 0, 0}},
	} {
		if got := matchGarminLegs(ids, legs(tc.offsets...)); !slices.Equal(got, tc.want) {
			t.Errorf("legs at %v = %v, want %v", tc.offsets, got, tc.want)
		}
	}
}

func formatInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func encodeSyntheticSingleActivityFIT(t *testing.T, t0 time.Time, sport typedef.Sport, subSport typedef.SubSport, extra ...proto.Message) []byte {
	t.Helper()
	sess := mesgdef.NewSession(nil)
	sess.Sport = sport
	sess.SubSport = subSport
	sess.StartTime = t0
	sess.Timestamp = t0.Add(180 * time.Second)
	sess.TotalElapsedTime = 180_000
	sess.TotalTimerTime = 180_000
	sess.TotalDistance = 150_000 // 1500 m

	makeRec := func(at time.Time, dist uint32) proto.Message {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = at
		r.Distance = dist
		return r.ToMesg(nil)
	}

	messages := []proto.Message{
		syntheticFileID(typedef.FileActivity, t0),
		makeRec(t0, 0),
		makeRec(t0.Add(90*time.Second), 75_000),
		makeRec(t0.Add(180*time.Second), 150_000),
		sess.ToMesg(nil),
	}
	raw, err := encodeSyntheticFIT(append(messages, extra...))
	if err != nil {
		t.Fatalf("encodeSyntheticFIT single activity: %v", err)
	}
	return raw
}

func TestLoadTopLevelActivityIDsExcludesChildrenAndDeduplicates(t *testing.T) {
	src := writeGarminSummarizedFixture(t, `[{
		"summarizedActivitiesExport": [
			{"activityId": 930001, "startTimeGmt": 1720000000000},
			{"activityId": 930002, "parentId": 930001, "startTimeGmt": 1720000000000},
			{"activityId": 930003, "startTimeGmt": 1720003600000},
			{"activityId": 930001, "startTimeGmt": 1720000000000}
		]
	}]`)

	ids := LoadTopLevelActivityIDs(src)
	want := []int64{930001, 930003}
	if !slices.Equal(ids, want) {
		t.Fatalf("LoadTopLevelActivityIDs = %v, want %v", ids, want)
	}
}

func TestActivitiesImporterSkipsNonActivityFITsWithoutImportLogRows(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()

	t0 := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	actFIT := encodeSyntheticSingleActivityFIT(t, t0, typedef.SportRunning, typedef.SubSportGeneric)
	monFIT, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.FileMonitoringB, t0),
	})
	if err != nil {
		t.Fatalf("encode monitoring FIT: %v", err)
	}
	sleepFIT, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.File(49), t0),
	})
	if err != nil {
		t.Fatalf("encode sleep FIT: %v", err)
	}

	entries := map[string][]byte{
		"athlete@example.com_700001.fit": actFIT,
	}
	for i := range 5 {
		entries["athlete@example.com_70010"+strconv.Itoa(i)+".fit"] = monFIT
		entries["athlete@example.com_70020"+strconv.Itoa(i)+".fit"] = sleepFIT
	}

	exportDir := t.TempDir()
	writeZipFiles(t,
		filepath.Join(exportDir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_0-_Part1.zip"),
		entries,
	)

	storeDir := t.TempDir()
	ufs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storeDir), nil, "local", storeDir, shadowfs.NewSchemaRenderer(), nil, 1, 50<<20, "", "", "")
	svc := importer.NewService(db, ufs, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
	t.Cleanup(svc.Close)

	var maxTotal int
	imp := &ActivitiesImporter{}
	res, err := imp.Import(ctx, ImportParams{
		Source:        NewDirSource(exportDir),
		UserID:        userID,
		DB:            db,
		ShadowFS:      ufs,
		ImportService: svc,
		OnProgress: func(_ int, total int, _ string) {
			if total > maxTotal {
				maxTotal = total
			}
		},
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Imported != 1 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("Import = %+v, want imported=1 skipped=0 errors=0", res)
	}
	if maxTotal != 1 {
		t.Fatalf("progress total = %d, want 1 (non-activity FITs excluded)", maxTotal)
	}

	var logCount int
	if err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM import_log WHERE user_id = $1`, userID).Scan(&logCount); err != nil {
		t.Fatalf("count import_log: %v", err)
	}
	if logCount != 1 {
		t.Fatalf("import_log count = %d, want 1 (no rows for non-activity FITs)", logCount)
	}
}

func TestActivityRecordingProfiles(t *testing.T) {
	for _, scenario := range []string{"absent", "selected", "deselected", "failed", "cancelled", "bad activity"} {
		t.Run(scenario, func(t *testing.T) {
			db, user := garminGearTestDB(t)
			svc := importer.NewService(db, nil, nil)
			svc.Stage1Deps = &enrichment.Stage1Deps{Weather: noopWeatherFetcher{}, Geocoder: noopReverseGeocoder{}}
			t.Cleanup(svc.Close)
			dir := t.TempDir()
			for i := range 3 {
				at := time.Date(2020+i, 1, 1, 8, 0, 0, 0, time.UTC)
				profile := mesgdef.NewUserProfile(nil)
				profile.Height = uint8(171 + i)
				if i == 0 {
					profile.Gender = typedef.GenderFemale
				}
				raw := encodeSyntheticSingleActivityFIT(t, at, typedef.SportCycling, typedef.SubSportGeneric, profile.ToMesg(nil))
				if i == 2 && scenario == "bad activity" {
					raw = []byte("unreadable")
				}
				writeZipFiles(t, filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files", "UploadedFiles_"+strconv.Itoa(i)+".zip"),
					map[string][]byte{"ride_" + strconv.Itoa(i) + ".fit": raw})
			}
			modules := []string{"activities"}
			wantHeight, wantGender := 173, "F"
			if scenario == "selected" || scenario == "deselected" || scenario == "failed" {
				path := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Wellness", "1_userBioMetricProfileData.json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				content := `[{"height":180}]`
				if scenario == "failed" {
					content = "{"
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				if scenario == "deselected" {
					wantHeight, wantGender = 0, ""
				} else {
					modules = append(modules, "profile")
				}
				if scenario == "selected" {
					wantHeight = 180
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "bad activity" || scenario == "cancelled" {
				wantHeight = 172
			}
			reg := NewRegistry()
			reg.Register(&ActivitiesImporter{})
			reg.Register(&ProfileImporter{})
			report, err := reg.RunModules(ctx, modules, ImportParams{Source: NewDirSource(dir), DB: db, UserID: user, ImportService: svc,
				OnProgress: func(i, total int, _ string) {
					if i == 3 && scenario == "cancelled" {
						p, err := db.GetUserProfile(ctx, user)
						if err != nil || p.HeightCm != nil || p.Gender != "" {
							t.Fatalf("profile written before end: %+v %v", p, err)
						}
						cancel()
					}
				}})
			if scenario == "cancelled" && !errors.Is(err, context.Canceled) || scenario != "cancelled" && err != nil {
				t.Fatalf("import: %+v %v", report, err)
			}
			if (scenario == "failed" || scenario == "bad activity") && len(report.Errors) == 0 {
				t.Fatal("expected an import error")
			}
			var height int
			var gender string
			if err := db.Pool.QueryRow(t.Context(), "SELECT COALESCE(height_cm,0),COALESCE(gender,'') FROM users WHERE id=$1", user).Scan(&height, &gender); err != nil || height != wantHeight || gender != wantGender {
				t.Fatalf("got %d %q, want %d %q, error %v, report %+v", height, gender, wantHeight, wantGender, err, report)
			}
		})
	}
}
