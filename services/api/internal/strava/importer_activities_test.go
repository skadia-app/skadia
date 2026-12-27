package strava

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestStravaActivityCommute(t *testing.T) {
	tests := []struct {
		name   string
		header []string
		row    []string
		want   bool
	}{
		{
			name:   "german old export second column 1.0",
			header: []string{"Aktivitäts-ID", "Pendeln", "Distanz", "Pendeln"},
			row:    []string{"1", "", "12.5", "1.0"},
			want:   true,
		},
		{
			name:   "german old export second column 0.0",
			header: []string{"Aktivitäts-ID", "Pendeln", "Distanz", "Pendeln"},
			row:    []string{"2", "", "12.5", "0.0"},
			want:   false,
		},
		{
			name:   "german new export first column true second column empty",
			header: []string{"Aktivitäts-ID", "Pendeln", "Distanz", "Pendeln"},
			row:    []string{"3", "true", "12.5", ""},
			want:   true,
		},
		{
			name:   "german new export both false",
			header: []string{"Aktivitäts-ID", "Pendeln", "Distanz", "Pendeln"},
			row:    []string{"4", "false", "12.5", "0.0"},
			want:   false,
		},
		{
			name:   "english old export second column 1.0",
			header: []string{"Activity ID", "Commute", "Distance", "Commute"},
			row:    []string{"5", "", "12.5", "1.0"},
			want:   true,
		},
		{
			name:   "english new export first column true",
			header: []string{"Activity ID", "Commute", "Distance", "Commute"},
			row:    []string{"6", "true", "12.5", "false"},
			want:   true,
		},
		{
			name:   "english new export both false",
			header: []string{"Activity ID", "Commute", "Distance", "Commute"},
			row:    []string{"7", "false", "12.5", "0.0"},
			want:   false,
		},
		{
			name:   "tag column commute fallback",
			header: []string{"Aktivitäts-ID", "Pendeln", "Tag"},
			row:    []string{"8", "", "riding| Commute"},
			want:   true,
		},
		{
			name:   "tag column without commute",
			header: []string{"Aktivitäts-ID", "Pendeln", "Tag"},
			row:    []string{"9", "false", "riding|workout"},
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := CSVHeader(tt.header)
			if got := isStravaCommute(tt.row, findCols(tt.header, "Pendeln", "Commute"), stravaTags(tt.row, hdr)); got != tt.want {
				t.Fatalf("isStravaCommute() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestActivitiesImporterPersistsCommuteFlag(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	storageDir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()

	runCase := func(t *testing.T, csvContent string, wantByStravaID map[int64]bool) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "activities.csv"), []byte(csvContent), 0600); err != nil {
			t.Fatal(err)
		}
		res, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{
			Source:        NewDirSource(dir),
			DB:            db,
			UserID:        userID,
			ImportService: svc,
			ShadowFS:      fs,
			Options:       importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
		})
		if err != nil || len(res.Errors) != 0 {
			t.Fatalf("Import failed: res=%+v err=%v", res, err)
		}
		for stravaID, want := range wantByStravaID {
			var got bool
			if err := db.Pool.QueryRow(t.Context(),
				`SELECT is_commute FROM activities WHERE user_id = $1 AND strava_activity_id = $2`,
				userID, stravaID,
			).Scan(&got); err != nil {
				t.Fatalf("query strava_id=%d: %v", stravaID, err)
			}
			if got != want {
				t.Fatalf("strava_id=%d is_commute = %v, want %v", stravaID, got, want)
			}
		}
	}

	t.Run("german old and new formats", func(t *testing.T) {
		csv := "Aktivitäts-ID,Aktivitätsdatum,Name der Aktivität,Aktivitätsart,Pendeln,Dateiname,Verstrichene Zeit,Pendeln\n" +
			"10001,\"01.05.2025, 07:30:00\",Morning Commute Old,Radfahrt,,,1800,1.0\n" +
			"10002,\"02.05.2025, 07:30:00\",Morning Commute New,Radfahrt,true,,1800,0.0\n" +
			"10003,\"03.05.2025, 07:30:00\",Leisure Ride,Radfahrt,false,,1800,0.0\n"
		runCase(t, csv, map[int64]bool{10001: true, 10002: true, 10003: false})
	})

	t.Run("english old and new formats", func(t *testing.T) {
		csv := "Activity ID,Activity Date,Activity Name,Activity Type,Commute,Filename,Elapsed Time,Commute\n" +
			"10004,\"May 4, 2025, 7:30:00 AM\",Evening Commute Old,Ride,,,1800,1.0\n" +
			"10005,\"May 5, 2025, 7:30:00 AM\",Evening Commute New,Ride,true,,1800,false\n" +
			"10006,\"May 6, 2025, 7:30:00 AM\",Weekend Ride,Ride,false,,1800,0.0\n"
		runCase(t, csv, map[int64]bool{10004: true, 10005: true, 10006: false})
	})
}

func TestMergeActivityDataKeepsDeviceClock(t *testing.T) {
	at := time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC)
	parsed := &model.ActivityData{LocalTimestamp: at.Add(2 * time.Hour), LocalTimestampUTC: at, DeviceTzOffsetQuarters: 8}
	base := &model.ActivityData{}
	mergeActivityData(base, parsed)
	if base.LocalTimestamp != parsed.LocalTimestamp || base.LocalTimestampUTC != at || base.DeviceTzOffsetQuarters != 8 {
		t.Fatalf("local=%v utc=%v quarters=%d", base.LocalTimestamp, base.LocalTimestampUTC, base.DeviceTzOffsetQuarters)
	}
}

func TestActivityWithoutFile(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	storageDir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()
	src := memorySource{files: map[string][][]string{"activities.csv": {
		{"Activity ID", "Activity Date", "Activity Type", "Elapsed Time", "Activity Description"},
		{"501", "Aug 10, 2025, 7:00:00 AM", "Ride", "1800", "Invented first line\nand a second one"},
		{"502", "Aug 11, 2025, 7:00:00 AM", "Yoga", "1800", ""},
	}}}
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: userID, ImportService: svc, ShadowFS: fs})
	if err != nil || len(result.Errors) != 0 || result.Imported != 2 {
		t.Fatalf("import = %+v, error %v", result, err)
	}
	var ride, yoga bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT bool_or(is_indoor) FILTER (WHERE strava_activity_id = 501),
		bool_or(is_indoor) FILTER (WHERE strava_activity_id = 502) FROM activities WHERE user_id = $1`, userID).Scan(&ride, &yoga); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.Pool.QueryRow(t.Context(), `SELECT original_filename FROM activities WHERE user_id = $1 AND strava_activity_id = 501`, userID).Scan(&name); err != nil || name != "strava_501.json" {
		t.Fatalf("file name = %q, error %v, want strava_501.json", name, err)
	}
	var description string
	var empty bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT max(description) FILTER (WHERE strava_activity_id = 501),
		bool_or(description IS NULL) FILTER (WHERE strava_activity_id = 502) FROM activities WHERE user_id = $1`, userID).Scan(&description, &empty); err != nil {
		t.Fatal(err)
	}
	if description != "Invented first line\nand a second one" || !empty {
		t.Errorf("description = %q, second one empty = %v", description, empty)
	}
	if ride || !yoga {
		t.Fatalf("indoor: ride=%v yoga=%v, want false and true", ride, yoga)
	}
}

func TestStravaMaxHeartRate(t *testing.T) {
	for _, tc := range []struct {
		row              []string
		preferred, other int
	}{
		{[]string{"150", "160"}, 160, 150},
		{[]string{"150", ""}, 0, 150},
		{[]string{"", "0", "170"}, 0, 170},
		{[]string{"150"}, 150, 0},
		{nil, 0, 0},
	} {
		cols := make([]int, len(tc.row))
		for i := range cols {
			cols[i] = i
		}
		if preferred, other := stravaMaxHeartRates(tc.row, cols); preferred != tc.preferred || other != tc.other {
			t.Errorf("stravaMaxHeartRates(%q) = %d, %d, want %d, %d", tc.row, preferred, other, tc.preferred, tc.other)
		}
	}
}

func TestParseStravaDateTime(t *testing.T) {
	want := time.Date(2025, 8, 10, 17, 5, 9, 0, time.UTC)
	for _, s := range []string{"Aug 10, 2025, 5:05:09 PM", "Aug 10, 2025, 17:05:09", "10 Aug 2025, 17:05:09", "10.08.2025, 17:05:09", "10.08.2025 17:05:09"} {
		if got, err := parseStravaDateTime(s); err != nil || !got.Equal(want) {
			t.Errorf("parseStravaDateTime(%q) = %v, %v, want %v", s, got, err, want)
		}
	}
}

// Exercise every record collection, including newly added row types. Gear,
// tags and the optional workout plan have separate ownership.
func TestMergeActivityDataKeepsRecordingRows(t *testing.T) {
	parsed := &model.ActivityData{SourceDevice: "Synthetic recorder", HasHighRateTrack: true}
	v := reflect.ValueOf(parsed).Elem()
	for sf, field := range v.Fields() {
		name := sf.Name
		switch name {
		case "WorkoutSteps", "ImportGearIDs", "ImportGearCandidates", "Tags":
			continue
		case "RecordingDevice", "DiveSettings":
			field.Set(reflect.New(field.Type().Elem()))
		default:
			switch field.Kind() {
			case reflect.Slice:
				if field.Type().Elem().Kind() == reflect.Struct || name == "RRIntervals" {
					field.Set(reflect.MakeSlice(field.Type(), 1, 1))
				}
			case reflect.Map:
				field.Set(reflect.MakeMap(field.Type()))
			}
		}
	}
	base := &model.ActivityData{Title: "Row title", DistanceM: 1200}
	mergeActivityData(base, parsed)
	got := reflect.ValueOf(base).Elem()
	for sf, field := range v.Fields() {
		if !field.IsZero() && !reflect.DeepEqual(field.Interface(), got.FieldByIndex(sf.Index).Interface()) {
			t.Errorf("missing recording field %s", sf.Name)
		}
	}
	if base.Title != "Row title" || base.DistanceM != 1200 {
		t.Fatal("row metadata or totals overwritten")
	}
}
