package strava

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type structuredLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

type structuredLogRecorder struct {
	mu      sync.Mutex
	records []structuredLogRecord
}

func (r *structuredLogRecorder) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= slog.LevelDebug
}

func (r *structuredLogRecorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := make(map[string]string)
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] += a.Value.Resolve().String()
		return true
	})
	r.mu.Lock()
	r.records = append(r.records, structuredLogRecord{
		level: rec.Level,
		msg:   rec.Message,
		attrs: attrs,
	})
	r.mu.Unlock()
	return nil
}

type boundLogHandler struct {
	slog.Handler
	attrs []slog.Attr
}

func (h boundLogHandler) Handle(ctx context.Context, rec slog.Record) error {
	rec = rec.Clone()
	rec.AddAttrs(h.attrs...)
	return h.Handler.Handle(ctx, rec)
}

func (h boundLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return boundLogHandler{Handler: h, attrs: attrs}
}

func (h boundLogHandler) WithGroup(string) slog.Handler { return h }

func (r *structuredLogRecorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	return boundLogHandler{Handler: r, attrs: attrs}
}
func (r *structuredLogRecorder) WithGroup(string) slog.Handler { return r }

func (r *structuredLogRecorder) snapshot() []structuredLogRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]structuredLogRecord, len(r.records))
	copy(out, r.records)
	return out
}

func captureStructuredLogs(t *testing.T) *structuredLogRecorder {
	t.Helper()
	rec := &structuredLogRecorder{}
	prev := slog.Default()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return rec
}

func assertLogsFreeOf(t *testing.T, records []structuredLogRecord, forbiddenKeys, forbiddenValues []string) {
	t.Helper()
	for _, r := range records {
		for _, v := range forbiddenValues {
			if strings.Contains(r.msg, v) {
				t.Errorf("log message %q leaked %q", r.msg, v)
			}
		}
		for _, fk := range forbiddenKeys {
			if got, ok := r.attrs[fk]; ok {
				t.Errorf("log %q included forbidden attr %q=%q", r.msg, fk, got)
			}
		}
		for k, val := range r.attrs {
			// Skip UUID identifier attributes so short numeric test values cannot
			// match random UUID hex substrings.
			if k == "user" || k == "user_id" || k == "id" || k == "activity_id" || k == "job_id" {
				continue
			}
			for _, v := range forbiddenValues {
				if strings.Contains(val, v) {
					t.Errorf("log %q attr %q=%q leaked %q", r.msg, k, val, v)
				}
			}
		}
	}
}

func TestPrivacyZonesImportOmitsPersonalDataFromLogsAndProgress(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertStravaTestUser(t, db)
	logs := captureStructuredLogs(t)

	const (
		secretAddr = "Example Private Lane 99"
		secretLat  = "46.123456"
		secretLng  = "8.654321"
	)
	src := writeTestStravaExport(t, "", "Adresse,Radius,Breitengrad & Längengrad\n"+secretAddr+",400 m,\""+secretLat+","+secretLng+"\"\nInvalid Row Address,400 m,not-a-coord\n", nil)
	type progressCall struct {
		current, total int
		msg            string
	}
	var calls []progressCall

	res, err := (&PrivacyZonesImporter{}).Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
		OnProgress: func(current, total int, msg string) {
			calls = append(calls, progressCall{current, total, msg})
		},
	})
	if !errors.Is(err, importutil.ErrFatalImport) {
		t.Fatalf("expected invalid zone to stop import: %v", err)
	}
	if res.Imported != 0 || len(calls) != 0 {
		t.Fatalf("invalid input produced writes or progress: %+v %+v", res, calls)
	}
	assertLogsFreeOf(t, logs.snapshot(),
		[]string{"name", "lat", "lng", "value"},
		[]string{secretAddr, secretLat, secretLng, "Invalid Row Address", "not-a-coord"},
	)
}

func TestProfileImportOmitsPersonalMetricsFromLogs(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertStravaTestUser(t, db)
	logs := captureStructuredLogs(t)

	src := memorySource{files: map[string][][]string{
		"profile.csv": {
			{"ID des Sportlers", "Geschlecht", "Gewicht"},
			{"424242", "Weiblich", "74.5"},
		},
		"general_preferences.csv": {
			{"Geburtsdatum", "Gewicht", "Funktionale Schwellenleistung", "Maximale Herzfrequenz"},
			{"15.04.1991", "74,5 kg", "265 W", "189"},
		},
	}}

	res, err := (&ProfileImporter{}).Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
	})
	if err != nil {
		t.Fatalf("ProfileImporter.Import: %v", err)
	}
	if res.Imported != 1 {
		t.Fatalf("Imported = %d, want 1", res.Imported)
	}

	assertLogsFreeOf(t, logs.snapshot(),
		[]string{"weight", "ftp", "max_hr", "gender", "date"},
		[]string{"74.5", "265", "189", "female", "Weiblich", "1991-04-15", "15.04.1991"},
	)
}

func TestOtherStravaImportersUseNeutralProgressLogsAndAlignedTotals(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertStravaTestUser(t, db)
	svc := newTestImportService(t, db)
	logs := captureStructuredLogs(t)

	// 1. Activities: progress omits title, unreadable activity file does not leak path.
	start := time.Date(2026, 6, 12, 8, 0, 0, 0, time.UTC)
	const (
		secretTitle       = "Commute from Home Address 12"
		secretMissingFile = "activities/private_missing_track.gpx"
	)
	gpx := buildSyntheticGPX(46.2, 8.200, 8.210, 5, start)
	activitiesCSV := "Aktivitäts-ID,Aktivitätsdatum,Name der Aktivität,Aktivitätsart,Verstrichene Zeit,Distanz,Dateiname\n" +
		"900010,\"12.06.2026, 08:00:00\"," + secretTitle + ",Radfahrt,120,0.8,activities/900010.gpx\n" +
		"900011,\"12.06.2026, 09:00:00\",Second Ride,Radfahrt,120,0.8," + secretMissingFile + "\n"
	src := writeTestStravaExport(t, activitiesCSV, "", map[string]string{
		"activities/900010.gpx": gpx,
	})

	var actMsgs []string
	if _, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{
		Source:        src,
		UserID:        userID,
		DB:            db,
		ImportService: svc,
		Options:       importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
		OnProgress: func(_, _ int, msg string) {
			actMsgs = append(actMsgs, msg)
		},
	}); err != nil {
		t.Fatalf("ActivitiesImporter.Import: %v", err)
	}
	wantAct := []string{"activities: 1/2", "activities: 2/2"}
	if len(actMsgs) != len(wantAct) || actMsgs[0] != wantAct[0] || actMsgs[1] != wantAct[1] {
		t.Fatalf("activities progress msgs = %v, want %v", actMsgs, wantAct)
	}

	// 2. Gear: Detect count aligns with Import progress (bikes + shoes + components),
	//    uses canonical "gear: current/total", and trailing skipped component still advances progress.
	const (
		secretBike = "My Secret Custom Bike"
		secretShoe = "My Secret Custom Shoe"
	)
	gearSrc := memorySource{files: map[string][][]string{
		"bikes.csv": {
			{"Fahrradname", "Fahrradmarke", "Fahrradmodell", "Fahrrad-Standardsportarten"},
			{secretBike, "Brand", "Model", "Ride"},
		},
		"shoes.csv": {
			{"Schuhname", "Schuhmarke", "Schuhmodell", "Schuh-Standardsportarten"},
			{secretShoe, "ShoeBrand", "ShoeModel", "Run"},
		},
		"components.csv": {
			{"Fahrradname", "Komponentenart", "Komponentenmarke", "Komponentenmodell"},
			{secretBike, "Kette", "ChainBrand", "ChainModel"},
			{"Unknown Orphan Bike", "Kette", "OtherBrand", "OtherModel"},
		},
	}}
	avail, detectedGear, err := (&GearImporter{}).Detect(gearSrc)
	if err != nil || !avail || detectedGear != 4 {
		t.Fatalf("GearImporter.Detect = (%v, %d, %v), want (true, 4, nil)", avail, detectedGear, err)
	}
	var gearMsgs []string
	if _, err := (&GearImporter{}).Import(ctx, ImportParams{
		Source: gearSrc,
		UserID: userID,
		DB:     db,
		OnProgress: func(_, _ int, msg string) {
			gearMsgs = append(gearMsgs, msg)
		},
	}); err != nil {
		t.Fatalf("GearImporter.Import: %v", err)
	}
	wantGear := []string{"gear: 1/4", "gear: 2/4", "gear: 3/4", "gear: 4/4"}
	if len(gearMsgs) != len(wantGear) {
		t.Fatalf("gear progress msgs = %v, want %v", gearMsgs, wantGear)
	}
	for i := range wantGear {
		if gearMsgs[i] != wantGear[i] {
			t.Errorf("gear progress[%d] = %q, want %q", i, gearMsgs[i], wantGear[i])
		}
	}

	// 3. Media: missing photo warning must NOT leak secretPhoto; trailing empty filename row still reaches 2/2.
	mediaDir := t.TempDir()
	const secretPhoto = "private_photo_20260612.Surname"
	if err := os.WriteFile(filepath.Join(mediaDir, "media.csv"), []byte("Medien-Dateiname,Medienunterschrift\nmedia/"+secretPhoto+",Caption\n,EmptyFileRow\n"), 0o644); err != nil {
		t.Fatalf("write media.csv: %v", err)
	}
	var mediaMsgs []string
	mediaRes, err := (&MediaImporter{}).Import(ctx, ImportParams{
		Source: NewDirSource(mediaDir),
		UserID: userID,
		DB:     db,
		OnProgress: func(_, _ int, msg string) {
			mediaMsgs = append(mediaMsgs, msg)
		},
	})
	if err != nil {
		t.Fatalf("MediaImporter.Import: %v", err)
	}
	wantMedia := []string{"media: 1/2", "media: 2/2"}
	if len(mediaMsgs) != len(wantMedia) || mediaMsgs[0] != wantMedia[0] || mediaMsgs[1] != wantMedia[1] {
		t.Fatalf("media progress msgs = %v, want %v", mediaMsgs, wantMedia)
	}
	if !slices.Equal(mediaRes.Errors, []string{"media row 1 (unknown): file not found"}) {
		t.Errorf("missing media diagnostic: %v", mediaRes.Errors)
	}
	for _, e := range mediaRes.Errors {
		if strings.Contains(e, secretPhoto) {
			t.Errorf("media error leaked photo filename: %q", e)
		}
	}

	// 4. Routes: missing GPX must not leak route name or GPX filename in result.Errors or import_log.error_msg.
	const (
		secretRouteName = "Home Secret Route"
		secretRouteFile = "secret_home_route.gpx"
	)
	routesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(routesDir, "routes.csv"), []byte("Route ID,Route Name,Filename,Sport Type\n1,"+secretRouteName+","+secretRouteFile+",Ride\n"), 0o644); err != nil {
		t.Fatalf("write routes.csv: %v", err)
	}
	var routeMsgs []string
	routeRes, err := (&RoutesImporter{}).Import(ctx, ImportParams{
		Source: NewDirSource(routesDir),
		UserID: userID,
		DB:     db,
		OnProgress: func(_, _ int, msg string) {
			routeMsgs = append(routeMsgs, msg)
		},
	})
	if err != nil {
		t.Fatalf("RoutesImporter.Import: %v", err)
	}
	if len(routeMsgs) != 1 || routeMsgs[0] != "routes: 1/1" {
		t.Fatalf("route progress msgs = %v, want [routes: 1/1]", routeMsgs)
	}
	if len(routeRes.Errors) != 1 {
		t.Fatalf("route errors = %v, want 1 error for missing gpx", routeRes.Errors)
	}
	for _, e := range routeRes.Errors {
		if strings.Contains(e, secretRouteName) || strings.Contains(e, secretRouteFile) {
			t.Errorf("route error leaked personal value: %q", e)
		}
	}
	var persistedErr *string
	if err := pool.QueryRow(ctx, `SELECT error_msg FROM import_log WHERE user_id = $1 AND import_type = 'route' ORDER BY created_at DESC LIMIT 1`, userID).Scan(&persistedErr); err != nil {
		t.Fatalf("query route import_log: %v", err)
	}
	if persistedErr == nil || *persistedErr != "file not found" {
		t.Errorf("missing or unsafe route diagnostic: %v", persistedErr)
	}

	assertLogsFreeOf(t, logs.snapshot(),
		[]string{"name", "file", "gear", "date"},
		[]string{secretTitle, secretMissingFile, secretBike, secretShoe, secretPhoto, "surname", secretRouteName, secretRouteFile},
	)
}

type privatePathStorage struct{ shadowfs.ShadowFS }

func (privatePathStorage) Put(_ context.Context, entry shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, fmt.Errorf("/storage/private-owner/%s: %w", entry.FileName, shadowfs.ErrQuotaExceeded)
}

func TestStravaStorageAndMediaDiagnostics(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	user := insertStravaTestUser(t, db)
	logs := captureStructuredLogs(t)
	const secretSport = "Private Sport Label"
	const video = "private-clip.mp4"
	const title = "Private Recording"
	const header = ",Aktivitäts-ID,Aktivitätsdatum,Aktivitätsart,Name der Aktivität,Dateiname,Verstrichene Zeit,Medien,Ausrüstung\n"
	const first = ",1001,\"13.08.2019, 09:00:00\",Ride,Synthetic ride,,3600,media/" + video + ",\n"
	const second = ",1002,\"14.08.2019, 09:00:00\"," + secretSport + "," + title + ",,3600,,Secret Shoes\n"
	svc := newTestImportService(t, db)
	src := writeTestStravaExport(t, header+first, "", map[string]string{
		"media/" + video: "\x00malformed video",
		"media.csv":      "Medien-Dateiname,Medienunterschrift\nmedia/" + video + ",Caption\n",
	})
	params := ImportParams{Source: src, DB: db, UserID: user, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
	if result, err := (&ActivitiesImporter{}).Import(ctx, params); err != nil || result.Imported != 1 {
		t.Fatalf("seed activity: %+v %v", result, err)
	}
	failure := privatePathStorage{}
	svc.ShadowFS = failure
	params.ShadowFS = failure
	media, err := (&MediaImporter{}).Import(ctx, params)
	if err != nil || !slices.Equal(media.Errors, []string{"media row 1 (mp4): storage quota exceeded"}) {
		t.Errorf("video storage failure: %+v %v", media, err)
	}
	params.Source = writeTestStravaExport(t, header+second, "", nil)
	result, err := (&ActivitiesImporter{}).Import(ctx, params)
	if err != nil || !slices.Equal(result.Errors, []string{"activity row 1 (csv): storage quota exceeded"}) {
		t.Errorf("activity storage failure: %+v %v", result, err)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'error' AND error_msg = 'storage quota exceeded' AND (import_type = 'video' OR metadata ? 'started_at')", user).Scan(&count); err != nil || count != 2 {
		t.Errorf("safe quota errors in history: %d %v", count, err)
	}
	// A NUL in the gear column reaches the database lookup, while the
	// activity label used to create its history entry remains valid.
	const third = ",1003,\"15.08.2019, 09:00:00\",Ride,Test ride,,3600,,Private Gear\x00\n"
	params.Source = writeTestStravaExport(t, header+third, "", nil)
	result, err = (&ActivitiesImporter{}).Import(ctx, params)
	if err != nil || !slices.Equal(result.Errors, []string{"activity gear row 1: database error"}) {
		t.Errorf("gear lookup failure: %+v %v", result, err)
	}
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'error' AND error_msg = 'database error'", user).Scan(&count); err != nil || count != 1 {
		t.Errorf("safe gear error in history: %d %v", count, err)
	}
	records := logs.snapshot()
	for _, msg := range []string{"importer: ffprobe failed", "importer: photo rendition failed", "strava: unmapped sport type", "strava activities: gear not found for activity assignment"} {
		if !slices.ContainsFunc(records, func(r structuredLogRecord) bool { return r.msg == msg }) {
			t.Errorf("missing log %q", msg)
		}
	}
	assertLogsFreeOf(t, records, []string{"raw_sport", "filename", "gear"}, []string{secretSport, video, title, "Secret Shoes", "Private Gear", "private-owner"})
}

func TestPrivacyZoneDecimalRadius(t *testing.T) {
	if got := parseRadiusToMeters("0,400 km"); got != 400 {
		t.Fatalf("radius %d, want 400 m", got)
	}
}

func TestStravaTrackWarningsKeepCSVActivities(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertStravaTestUser(t, db)
	csv := ",Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time\n" +
		",301,\"13.08.2019, 09:00:00\",Ride,Synthetic A,activities/missing.fit.gz,300\n" +
		",302,\"14.08.2019, 09:00:00\",Ride,Synthetic B,activities/invalid.fit,300\n" +
		",303,\"15.08.2019, 09:00:00\",Ride,Synthetic C,,300\n"
	src := writeTestStravaExport(t, csv, "", map[string]string{"activities/invalid.fit": "invalid synthetic track"})
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: user, ImportService: newTestImportService(t, db), Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}})
	if err != nil || result.Imported != 3 || len(result.Errors) != 2 || result.Errors[0] != "activity row 1 (fit): file not found" || !strings.HasPrefix(result.Errors[1], "activity row 2 (fit): ") {
		t.Fatalf("result %+v, %v", result, err)
	}
	var warnings int
	err = db.Pool.QueryRow(t.Context(), "SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'completed' AND error_msg IS NOT NULL", user).Scan(&warnings)
	if err != nil || warnings != 2 {
		t.Fatalf("history warnings %d, %v", warnings, err)
	}
}

func TestStravaUnreadableCSVRemainsSelectable(t *testing.T) {
	src := writeTestStravaExport(t, "a,b\n1,2,3\n", "", map[string]string{"media.csv": "a,b\n1,2,3\n"})
	for _, imp := range []DataImporter{&ActivitiesImporter{}, &MediaImporter{}} {
		if ok, count, err := imp.Detect(src); !ok || count != 0 || err == nil {
			t.Fatalf("%s detection %v %d %v", imp.Name(), ok, count, err)
		}
		result, err := imp.Import(t.Context(), ImportParams{Source: src})
		if err != nil || len(result.Errors) != 1 || !strings.HasSuffix(result.Errors[0], "file 1 (csv): invalid format") {
			t.Fatalf("%s result %+v, %v", imp.Name(), result, err)
		}
	}
}

func TestProfileImportReportsFailedWritesAndReads(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	dir := t.TempDir()
	src := NewDirSource(dir)
	params := ImportParams{Source: src, DB: db, UserID: "invalid-id"}
	for _, tc := range []struct{ input, reason string }{
		{"Sex,Weight\nFemale\n", "profile file 1 (csv): invalid format"},
		{"Sex,Weight\nFemale,70\n", "profile 1: database error"},
	} {
		if err := os.WriteFile(filepath.Join(dir, "profile.csv"), []byte(tc.input), 0600); err != nil {
			t.Fatal(err)
		}
		res, err := (&ProfileImporter{}).Import(t.Context(), params)
		if err != nil || res.Imported != 0 || !slices.Equal(res.Errors, []string{tc.reason}) {
			t.Fatalf("profile result = %+v, %v", res, err)
		}
	}
}
