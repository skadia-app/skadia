package strava

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

func TestBuildStravaCSVSourceFileUsesCanonicalActivityTags(t *testing.T) {
	startedAt := time.Date(2026, 5, 3, 9, 8, 0, 0, time.UTC)
	data := &model.ActivityData{
		SportType:      "cycling",
		SubType:        "mountain",
		StartedAt:      startedAt,
		DistanceM:      12345,
		ElapsedTimeS:   3661,
		ElevationGainM: 321,
	}
	hdr := map[string]int{"Name": 0, "Activity ID": 1}
	row := []string{"Morning MTB", "123"}

	file, err := buildStravaCSVSourceFile("user-1", 123, data, "Morning MTB", row, hdr)
	if err != nil {
		t.Fatalf("buildStravaCSVSourceFile: %v", err)
	}

	if file.entry.FileName != "strava_123.json" {
		t.Fatalf("FileName = %q, want strava_123.json", file.entry.FileName)
	}
	if file.entry.Tags["format"] != "strava_csv" {
		t.Fatalf("format tag = %q, want strava_csv", file.entry.Tags["format"])
	}
	if file.entry.Tags["source"] != "strava" {
		t.Fatalf("source tag = %q, want strava", file.entry.Tags["source"])
	}
	if file.entry.Tags["time"] != "0908" {
		t.Fatalf("time tag = %q, want 0908", file.entry.Tags["time"])
	}
	if file.entry.Tags["sport"] != "cycling" || file.entry.Tags["subCategory"] != "mountain" {
		t.Fatalf("taxonomy tags = %#v, want cycling/mountain", file.entry.Tags)
	}
	if data.FileHash != "" || data.FileFormat != "" {
		t.Fatalf("buildStravaCSVSourceFile mutated data file metadata: hash %q format %q", data.FileHash, data.FileFormat)
	}
}

func TestStravaActivityGearNamesReadsEveryGearColumn(t *testing.T) {
	for name, tc := range map[string]struct {
		header, row, want []string
	}{
		"german with number":  {[]string{"Aktivitäts-ID", "Aktivitätsausrüstung", "Ausrüstung"}, []string{"123", "Test bike", "4711.0"}, []string{"Test bike", "4711.0"}},
		"english with number": {[]string{"Activity ID", "Activity Gear", "Gear"}, []string{"123", "Test bike", "4711.0"}, []string{"Test bike", "4711.0"}},
		"only later column":   {[]string{"Aktivitäts-ID", "Aktivitätsausrüstung", "Ausrüstung"}, []string{"123", "", "Test bike"}, []string{"Test bike"}},
		"empty":               {[]string{"Aktivitäts-ID", "Aktivitätsausrüstung", "Ausrüstung"}, []string{"123", " ", ""}, nil},
		"no gear column":      {[]string{"Aktivitäts-ID", "Name der Aktivität"}, []string{"123", "Ride"}, nil},
	} {
		if got := stravaActivityGearNames(tc.row, CSVHeader(tc.header)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: names = %q, want %q", name, got, tc.want)
		}
	}
}

func TestResolveStravaActivityGear(t *testing.T) {
	failed := errors.New("lookup failed")
	lookup := func(name string) (namedGear, error) {
		switch name {
		case "Test bike", "Same bike":
			return namedGear{ids: []string{"bike"}}, nil
		case "Other bike":
			return namedGear{ids: []string{"other"}}, nil
		case "Two bikes":
			return namedGear{ids: []string{"bike", "second"}}, nil
		case "Converted":
			return namedGear{ids: []string{"bike"}, open: true}, nil
		case "broken":
			return namedGear{}, failed
		}
		return namedGear{}, nil
	}
	for _, tc := range []struct {
		names []string
		want  string
		open  []string
		err   error
	}{
		{nil, "", nil, nil},
		{[]string{"4711.0"}, "", nil, nil},
		{[]string{"4711.0", "Test bike"}, "bike", nil, nil},
		{[]string{"Test bike", "4711.0"}, "bike", nil, nil},
		{[]string{"Test bike", "Same bike"}, "bike", nil, nil},
		{[]string{"Two bikes"}, "", []string{"bike", "second"}, nil},
		{[]string{"Two bikes", "Test bike"}, "bike", nil, nil},
		{[]string{"Test bike", "Other bike"}, "", []string{"bike", "other"}, nil},
		{[]string{"Converted"}, "", []string{"bike"}, nil},
		{[]string{"Converted", "Test bike"}, "bike", nil, nil},
		{[]string{"broken"}, "", nil, failed},
	} {
		got, open, err := resolveStravaActivityGear(tc.names, lookup)
		if got != tc.want || !slices.Equal(open, tc.open) || !errors.Is(err, tc.err) {
			t.Errorf("%q = %q, %q, %v, want %q, %q, %v", tc.names, got, open, err, tc.want, tc.open, tc.err)
		}
	}
}

func TestBuildStravaCSVSourceFileHashIgnoresCanonicalSportMapping(t *testing.T) {
	startedAt := time.Date(2026, 5, 3, 9, 8, 0, 0, time.UTC)
	hdr := map[string]int{"Name": 0, "Activity ID": 1}
	row := []string{"Bouldern", "123"}
	oldMapping := &model.ActivityData{SportType: "generic", StartedAt: startedAt}
	newMapping := &model.ActivityData{SportType: "rock_climbing", SubType: "bouldering", StartedAt: startedAt}

	oldFile, err := buildStravaCSVSourceFile("user-1", 123, oldMapping, "Bouldern", row, hdr)
	if err != nil {
		t.Fatalf("old mapping buildStravaCSVSourceFile: %v", err)
	}
	newFile, err := buildStravaCSVSourceFile("user-1", 123, newMapping, "Bouldern", row, hdr)
	if err != nil {
		t.Fatalf("new mapping buildStravaCSVSourceFile: %v", err)
	}
	if oldFile.hash != newFile.hash {
		t.Fatalf("hash changed across canonical sport remap: %q != %q", oldFile.hash, newFile.hash)
	}
}

func TestBuildStravaCSVSourceFileIsDeterministic(t *testing.T) {
	startedAt := time.Date(2026, 5, 3, 9, 8, 0, 0, time.UTC)
	hdr := map[string]int{"Name": 0, "Activity ID": 1}
	row := []string{"Morning MTB", "123"}
	data := &model.ActivityData{
		SportType:      "cycling",
		SubType:        "mountain",
		StartedAt:      startedAt,
		DistanceM:      12345,
		ElapsedTimeS:   3661,
		ElevationGainM: 321,
	}

	first, err := buildStravaCSVSourceFile("user-1", 123, data, "Morning MTB", row, hdr)
	if err != nil {
		t.Fatalf("first buildStravaCSVSourceFile: %v", err)
	}
	second, err := buildStravaCSVSourceFile("user-1", 123, data, "Morning MTB", row, hdr)
	if err != nil {
		t.Fatalf("second buildStravaCSVSourceFile: %v", err)
	}
	if first.hash != second.hash {
		t.Fatalf("hash changed between identical builds: %q != %q", first.hash, second.hash)
	}
	if string(first.data) != string(second.data) {
		t.Fatalf("CSV sidecar bytes changed between identical builds:\nfirst=%s\nsecond=%s", first.data, second.data)
	}
}

func TestMergeActivityDataPreservesCommuteEvidence(t *testing.T) {
	base := &model.ActivityData{SportType: "cycling"}
	parsed := &model.ActivityData{SportType: "cycling", IsCommute: true}

	mergeActivityData(base, parsed)

	if !base.IsCommute {
		t.Fatal("IsCommute = false, want true from parsed activity data")
	}
}

func TestStravaCSVOnlyDuplicateNeedsNoStorage(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()
	data := []byte("Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time\n101,\"13.08.2019, 09:00:00\",Ride,Training,,3600\n")
	csvDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(csvDir, "activities.csv"), data, 0600); err != nil {
		t.Fatal(err)
	}
	params := ImportParams{Source: NewDirSource(csvDir), DB: db, UserID: userID, ImportService: svc, ShadowFS: fs, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
	for i := range 2 {
		res, err := (&ActivitiesImporter{}).Import(t.Context(), params)
		if err != nil || len(res.Errors) != 0 || res.Skipped != i || res.Imported != 1-i {
			t.Fatalf("import %d: %+v %v", i, res, err)
		}
		params.ShadowFS = unavailableCSVStorage{fs}
	}
}

func TestBuildStravaCSVSourceFileStoresAllTotals(t *testing.T) {
	data := &model.ActivityData{
		SportType:       "cycling",
		StartedAt:       time.Date(2026, 5, 3, 9, 8, 0, 0, time.UTC),
		ElapsedTimeS:    3661,
		MovingTimeS:     3500,
		DistanceM:       12345,
		ElevationGainM:  321,
		ElevationLossM:  300,
		AvgSpeedMS:      3.5,
		MaxSpeedMS:      9.25,
		MaxElevationM:   900,
		MinElevationM:   300,
		AvgHeartRate:    140,
		MaxHeartRate:    175,
		AvgCadence:      85,
		TotalCalories:   640,
		AvgTemperatureC: 11.5,
	}
	file, err := buildStravaCSVSourceFile("user-1", 123, data, "Ride", []string{"Ride", "123"}, map[string]int{"Name": 0, "Activity ID": 1})
	if err != nil {
		t.Fatalf("buildStravaCSVSourceFile: %v", err)
	}
	mf, err := sidecar.ParseManualActivityFile(file.data)
	if err != nil {
		t.Fatalf("parse sidecar: %v", err)
	}
	if mf.ElapsedTimeS != 3661 || mf.MovingTimeS != 3500 || mf.DistanceM != 12345 ||
		mf.ElevationGainM != 321 || mf.ElevationLossM != 300 || mf.AvgSpeedMS != 3.5 || mf.MaxSpeedMS != 9.25 ||
		mf.MaxElevationM != 900 || mf.MinElevationM != 300 || mf.AvgHeartRate != 140 || mf.MaxHeartRate != 175 ||
		mf.AvgCadence != 85 || mf.TotalCalories != 640 || mf.AvgTempC != 11.5 {
		t.Fatalf("sidecar totals not round-tripped: %+v", mf)
	}
}

func TestCSVTimesAndRecordingPrecedence(t *testing.T) {
	start := time.Date(2023, 5, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		header, row     []string
		elapsed, moving int
	}{
		{"CSV reports moving time", []string{"Activity ID", "Elapsed Time", "Moving Time"}, []string{"98765", "33900", "1400.0"}, 33900, 1400},
		{"elapsed only", []string{"Aktivitäts-ID", "Verstrichene Zeit"}, []string{"98765", "2220"}, 2220, 0},
		{"moving only", []string{"Aktivitäts-ID", "Bewegungszeit"}, []string{"98765", "1200"}, 1200, 1200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &model.ActivityData{StartedAt: start}
			applyCSVTimes(base, tc.row, CSVHeader(tc.header))
			if base.ElapsedTimeS != tc.elapsed || base.MovingTimeS != tc.moving || base.TimerTimeS != nil || !base.EndedAt.Equal(start.Add(time.Duration(tc.elapsed)*time.Second)) {
				t.Fatalf("CSV total=%d timer=%v moving=%d end=%v", base.ElapsedTimeS, base.TimerTimeS, base.MovingTimeS, base.EndedAt)
			}
			fileStart := start.Add(time.Minute)
			parsed := &model.ActivityData{
				StartedAt: fileStart, EndedAt: fileStart.Add(8 * time.Hour), ElapsedTimeS: 8 * 3600, TimerTimeS: new(1540), MovingTimeS: 1430,
				Events: []model.EventRecord{{Timestamp: fileStart.Add(10 * time.Minute), EventType: 1}},
			}
			mergeActivityData(base, parsed)
			wantMoving := parsed.MovingTimeS
			if !base.StartedAt.Equal(fileStart) || !base.EndedAt.Equal(parsed.EndedAt) || base.ElapsedTimeS != 8*3600 || base.TimerTimeS == nil || *base.TimerTimeS != 1540 || base.MovingTimeS != wantMoving || len(base.Events) != 1 {
				t.Fatalf("merged total=%d timer=%v moving=%d events=%d", base.ElapsedTimeS, base.TimerTimeS, base.MovingTimeS, len(base.Events))
			}
		})
	}
}

func TestCSVTimesRespectExplicitZeroMovement(t *testing.T) {
	// An exported summary can have known movement but no timer or samples.
	// Keep an unknown movement eligible for the CSV fallback.
	for _, known := range []bool{false, true} {
		base := &model.ActivityData{ElapsedTimeS: 1200, MovingTimeS: 600}
		file := &model.ActivityData{ElapsedTimeS: 1200}
		want := 600
		if known {
			file.ExportedMovingTimeS = new(0)
			want = 0
		}
		mergeActivityData(base, file)
		if base.MovingTimeS != want || base.TimerTimeS != nil {
			t.Errorf("known=%t: moving=%d, want %d, timer=%v", known, base.MovingTimeS, want, base.TimerTimeS)
		}
	}
}
