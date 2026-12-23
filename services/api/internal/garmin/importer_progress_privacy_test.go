package garmin

import (
	"archive/zip"
	"bytes"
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

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type garminLogRecord struct {
	msg   string
	attrs map[string]string
}

type garminLogRecorder struct {
	mu      sync.Mutex
	records []garminLogRecord
}

func (r *garminLogRecorder) Enabled(_ context.Context, lvl slog.Level) bool {
	return lvl >= slog.LevelDebug
}

func (r *garminLogRecorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := make(map[string]string)
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] += a.Value.Resolve().String()
		return true
	})
	r.mu.Lock()
	r.records = append(r.records, garminLogRecord{msg: rec.Message, attrs: attrs})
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

func (r *garminLogRecorder) WithAttrs(attrs []slog.Attr) slog.Handler {
	return boundLogHandler{Handler: r, attrs: attrs}
}
func (r *garminLogRecorder) WithGroup(string) slog.Handler { return r }

func (r *garminLogRecorder) snapshot() []garminLogRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]garminLogRecord, len(r.records))
	copy(out, r.records)
	return out
}

func insertGarminProgressTestUser(t *testing.T, db *database.DB) string {
	t.Helper()
	uid := uuid.NewString()
	_, err := db.Pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		uid,
		"garmintest_"+uid[:8],
		"garmintest_"+uid[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
	})
	return uid
}

func TestGarminImportersOmitPersonalDataAndAlignProgressTotals(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	userID := insertGarminProgressTestUser(t, db)

	rec := &garminLogRecorder{}
	prev := slog.Default()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() { slog.SetDefault(prev) })

	const (
		secretEmail     = "athlete@example.com"
		secretNestedTag = "PrivateHomeSuffix"
		secretGear      = "Personal Custom Bike 2026"
		secretCourseA   = "Home Street 7 to Office Loop"
		secretCourseB   = "Secret Weekend Trail"
		secretBadBirth  = "1991-99-99-secret"
		secretBadSleep  = "2026-06-15T25:99:00.0"
		secretBadWeight = "2026-06-16T25:99:00.0"
	)

	dir := t.TempDir()

	// 1. Activities ZIP with:
	//    - one nested email-prefixed GPX entry (invalid XML so parse warning + error fire)
	//    - one non-activity FIT file (type 32 monitoring) that Detect skips -> Import must also skip it
	zipDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files")
	if err := os.MkdirAll(zipDir, 0o755); err != nil {
		t.Fatalf("mkdir zipDir: %v", err)
	}
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("nested/" + secretEmail + "_90012345_" + secretNestedTag + ".gpx")
	if err != nil {
		t.Fatalf("create gpx entry: %v", err)
	}
	if _, err := w.Write([]byte("not-valid-gpx")); err != nil {
		t.Fatalf("write gpx entry: %v", err)
	}
	// Use a complete synthetic monitoring FIT, independent of malformed inputs.
	wFit, err := zw.Create(secretEmail + "_99999999.fit")
	if err != nil {
		t.Fatalf("create non-activity fit entry: %v", err)
	}
	monitoring, err := os.ReadFile("testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	if got := ReadFITFileType(monitoring); got != fitFileTypeMonitoringB {
		t.Fatalf("expected genuine monitoring fixture, got %d", got)
	}
	if _, err := wFit.Write(monitoring); err != nil {
		t.Fatalf("write non-activity fit entry: %v", err)
	}
	corrupt, err := zw.Create(secretEmail + "_corrupt.fit")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := corrupt.Write([]byte("not a FIT")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	if err := os.WriteFile(filepath.Join(zipDir, "UploadedFiles_0-_Part1.zip"), zipBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write UploadedFiles zip: %v", err)
	}

	// 2. Profile with malformed birthDate (must not echo in DB error or warning logs)
	userDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-User")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatalf("mkdir userDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "user_profile.json"), []byte(`{"gender":"FEMALE","birthDate":"`+secretBadBirth+`"}`), 0o644); err != nil {
		t.Fatalf("write user_profile.json: %v", err)
	}

	// 3. Gear JSON
	fitnessDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness")
	if err := os.MkdirAll(fitnessDir, 0o755); err != nil {
		t.Fatalf("mkdir fitnessDir: %v", err)
	}
	// Force a database failure on this user's gear only. The rejected gear
	// uses the fallback identifier derived from its custom display name.
	constraint := "gear_rejection_" + strings.ReplaceAll(userID, "-", "")
	if _, err := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE gear ADD CONSTRAINT %s CHECK (user_id <> '%s') NOT VALID", constraint, userID)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, "ALTER TABLE gear DROP CONSTRAINT "+constraint); err != nil {
			t.Error(err)
		}
	}()
	gearJSON := `[{"gearDTOS":[{"gearTypeName":"Bike","customMakeModel":"` + secretGear + `","gearStatusName":"ACTIVE"}]}]`
	if err := os.WriteFile(filepath.Join(fitnessDir, secretEmail+"_gear.json"), []byte(gearJSON), 0o644); err != nil {
		t.Fatalf("write gear.json: %v", err)
	}

	// 4. Courses across TWO files to verify aggregated monotonic progress (1/2, 2/2) + one unreadable JSON file
	routingDir := filepath.Join(dir, "DI-Connect-Routing")
	if err := os.MkdirAll(routingDir, 0o755); err != nil {
		t.Fatalf("mkdir routingDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(routingDir, secretEmail+"_courses_1.json"),
		[]byte(`[{"courseId":101,"courseName":"`+secretCourseA+`","courseType":"hiking","geoPoints":[{"latitude":46.0,"longitude":8.0}]}]`), 0o644); err != nil {
		t.Fatalf("write courses_1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(routingDir, secretEmail+"_courses_2.json"),
		[]byte(`[{"courseId":102,"courseName":"`+secretCourseB+`","courseType":"hiking","geoPoints":[{"latitude":46.1,"longitude":8.1}]}]`), 0o644); err != nil {
		t.Fatalf("write courses_2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(routingDir, secretEmail+"_courses_3.json"),
		[]byte(`{invalid-json`), 0o644); err != nil {
		t.Fatalf("write courses_3: %v", err)
	}

	// 5. Health files with invalid timestamps (must not echo timestamps in logs or errors)
	wellnessDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Wellness")
	if err := os.MkdirAll(wellnessDir, 0o755); err != nil {
		t.Fatalf("mkdir wellnessDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wellnessDir, secretEmail+"_sleepData.json"),
		[]byte(`[{"calendarDate":"2026-06-15","sleepStartTimestampGMT":"`+secretBadSleep+`","sleepEndTimestampGMT":"2026-06-16T06:00:00.0"}]`), 0o644); err != nil {
		t.Fatalf("write sleepData: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wellnessDir, secretEmail+"_userBioMetrics.json"),
		[]byte(`[{"weight":{"weight":75000,"timestampGMT":"`+secretBadWeight+`"}}]`), 0o644); err != nil {
		t.Fatalf("write userBioMetrics: %v", err)
	}

	src := NewDirSource(dir)

	// Only the confirmed monitoring file is excluded. The corrupt FIT must be diagnosed.
	avail, detectedAct, err := (&ActivitiesImporter{}).Detect(src)
	if err != nil || !avail || detectedAct != 2 {
		t.Errorf("ActivitiesImporter.Detect = (%v, %d, %v), want (true, 2, nil)", avail, detectedAct, err)
	}
	var actProgress []string
	actRes, err := (&ActivitiesImporter{}).Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
		OnProgress: func(current, total int, msg string) {
			if current != len(actProgress)+1 || total != 2 {
				t.Errorf("activities counters = (%d, %d), want consecutive counters out of 2", current, total)
			}
			actProgress = append(actProgress, msg)
		},
	})
	if err != nil {
		t.Fatalf("ActivitiesImporter.Import: %v", err)
	}
	if !slices.Equal(actProgress, []string{"activities: 1/2", "activities: 2/2"}) {
		t.Errorf("activities progress = %v, want [activities: 1/2 activities: 2/2]", actProgress)
	}

	if len(actRes.Errors) != 2 || !strings.HasPrefix(actRes.Errors[1], "activity 2 (fit): ") || actRes.Skipped != 0 {
		t.Errorf("expected two diagnosed parse failures: %+v", actRes)
	}
	if available, count, err := (&MonitoringFITImporter{}).Detect(src); err != nil || !available || count != 1 {
		t.Fatalf("monitoring detection: %v %d %v", available, count, err)
	}
	if err := ProcessMonitoringFIT(ctx, db, failingHealthStorage{}, monitoring, userID); !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("monitoring storage failure = %v", err)
	}
	// Profile
	if _, err := (&ProfileImporter{}).Import(ctx, ImportParams{Source: src, UserID: userID, DB: db}); err != nil {
		t.Fatalf("ProfileImporter.Import: %v", err)
	}

	// Gear
	var gearProgress []string
	gearRes, err := (&GearImporter{}).Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
		OnProgress: func(_, _ int, msg string) {
			gearProgress = append(gearProgress, msg)
		},
	})
	if err != nil {
		t.Fatalf("GearImporter.Import: %v", err)
	}
	if len(gearProgress) != 1 || gearProgress[0] != "gear: 1/1" {
		t.Fatalf("gear progress = %v, want [gear: 1/1]", gearProgress)
	}

	if !slices.Equal(gearRes.Errors, []string{"gear row 1: database error"}) {
		t.Errorf("gear errors: %v", gearRes.Errors)
	}

	// Courses: Detect counts 2 valid courses across files; Import must emit 1/2 then 2/2.
	avail, detectedCourses, err := (&CoursesImporter{}).Detect(src)
	if err != nil || !avail || detectedCourses != 2 {
		t.Fatalf("CoursesImporter.Detect = (%v, %d, %v), want (true, 2, nil)", avail, detectedCourses, err)
	}
	var courseProgress []string
	courseRes, err := (&CoursesImporter{}).Import(ctx, ImportParams{
		Source: src,
		UserID: userID,
		DB:     db,
		OnProgress: func(_, _ int, msg string) {
			courseProgress = append(courseProgress, msg)
		},
	})
	if err != nil {
		t.Fatalf("CoursesImporter.Import: %v", err)
	}
	if len(courseProgress) != 2 || courseProgress[0] != "courses: 1/2" || courseProgress[1] != "courses: 2/2" {
		t.Fatalf("courses progress = %v, want [courses: 1/2 courses: 2/2]", courseProgress)
	}

	// Health
	healthRes, err := (&StepsImporter{}).Import(ctx, ImportParams{Source: src, UserID: userID, DB: db})
	if err != nil {
		t.Fatalf("StepsImporter.Import: %v", err)
	}

	if len(courseRes.Errors) != 1 || !slices.Equal(healthRes.Errors, []string{
		"health sleep file 1 record 1 (sleep_start): invalid timestamp format",
		"health weight file 1 record 1 (measured_at): invalid timestamp format",
	}) {
		t.Errorf("course=%v health=%v", courseRes.Errors, healthRes.Errors)
	}

	secrets := []string{
		secretEmail,
		secretNestedTag,
		secretGear,
		secretCourseA,
		secretCourseB,
		secretBadBirth,
		secretBadSleep,
		secretBadWeight,
	}

	// Check all persisted job error slices across all importers.
	allErrors := append(append(append(actRes.Errors, gearRes.Errors...), courseRes.Errors...), healthRes.Errors...)
	for _, errMsg := range allErrors {
		for _, secret := range secrets {
			if strings.Contains(errMsg, secret) {
				t.Errorf("job error %q leaked %q", errMsg, secret)
			}
		}
	}

	// Check persisted import_log.error_msg and name suppression on import_log.filename.
	rows, err := pool.Query(ctx, `SELECT filename, COALESCE(error_msg, '') FROM import_log WHERE user_id = $1`, userID)
	if err != nil {
		t.Fatalf("query import_log: %v", err)
	}
	defer rows.Close()
	historyErrors := 0
	for rows.Next() {
		var fname, errMsg string
		if err := rows.Scan(&fname, &errMsg); err != nil {
			t.Fatalf("scan import_log: %v", err)
		}
		if errMsg != "" {
			historyErrors++
		}
		if fname != "" {
			t.Errorf("import_log.filename leaked email: %q", fname)
		}
		for _, secret := range secrets {
			if strings.Contains(errMsg, secret) {
				t.Errorf("import_log.error_msg %q leaked %q", errMsg, secret)
			}
		}
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if historyErrors != 3 {
		t.Errorf("expected gear and both activity failures in history, got %d", historyErrors)
	}

	// Check all structured server logs deterministically.
	forbiddenKeys := []string{"file", "zip", "name", "ts", "date"}
	sawQuota := false
	for _, r := range rec.snapshot() {
		if r.attrs["reason"] == "storage quota exceeded" {
			sawQuota = true
		}
		for _, fk := range forbiddenKeys {
			if got, ok := r.attrs[fk]; ok {
				t.Errorf("log %q included forbidden attr %q=%q", r.msg, fk, got)
			}
		}
		for _, secret := range secrets {
			if strings.Contains(r.msg, secret) {
				t.Errorf("log message %q leaked %q", r.msg, secret)
			}
		}
		for k, val := range r.attrs {
			if k == "user" || k == "user_id" {
				continue
			}
			for _, secret := range secrets {
				if strings.Contains(val, secret) {
					t.Errorf("log %q attr %q=%q leaked %q", r.msg, k, val, secret)
				}
			}
		}
	}
	if !sawQuota {
		t.Error("health storage quota failure missing")
	}
}

type failingHealthStorage struct{ shadowfs.ShadowFS }

func (failingHealthStorage) Put(_ context.Context, entry shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, fmt.Errorf("private/%s: %w", entry.FileName, shadowfs.ErrQuotaExceeded)
}

func TestGarminDelayedActivityFileID(t *testing.T) {
	// Simulate a file ID after multiple device messages, past a short prefix.
	var messages []proto.Message
	start := syntheticFixtureTimeMin
	for range 3000 {
		messages = append(messages, syntheticDeviceInfo(start))
	}
	session := mesgdef.NewSession(nil)
	session.StartTime = start
	session.Timestamp = start.Add(time.Minute)
	session.Sport = typedef.SportCycling
	session.TotalElapsedTime = 60000
	session.TotalTimerTime = 60000
	messages = append(messages, syntheticFileID(typedef.FileActivity, start), session.ToMesg(nil))
	data, err := encodeSyntheticFIT(messages)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"delayed.fit": data})
	src := NewDirSource(dir)
	files, err := src.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil || len(files) != 1 {
		t.Fatalf("archives %v, %v", files, err)
	}
	zr, err := OpenExportZIP(src, files[0])
	if err != nil {
		t.Fatal(err)
	}
	probe := zr.probe(0)
	zr.Close()
	if _, err := probe.classify(nil); err != errLateFITID {
		t.Fatalf("expected deferred classification, got %v", err)
	}
	if available, count, err := (&ActivitiesImporter{}).Detect(src); err != nil || !available || count != 1 {
		t.Fatalf("delayed activity detection: %v %d %v", available, count, err)
	}
	db := &database.DB{Pool: testdb.Open(t)}
	svc := importer.NewService(db, nil, nil)
	defer svc.Close()
	res, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: insertGarminProgressTestUser(t, db), Source: src, ImportService: svc})
	if err != nil || res.Imported != 1 || len(res.Errors) != 0 {
		t.Fatalf("delayed activity: %+v %v", res, err)
	}
	if kind, err := probe.classify(nil); err != nil || kind != fitFileTypeActivity {
		t.Fatalf("classification not reused: %d %v", kind, err)
	}
}

func TestGarminHealthRecordFailuresInHistory(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertGarminProgressTestUser(t, db)
	dir := t.TempDir()
	agg := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Aggregator")
	if err := os.MkdirAll(agg, 0700); err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{
		`[{"calendarDate":"private-invalid-date"},{"calendarDate":"2026-02-01","totalSteps":321}]`,
		`[{"calendarDate":"private-invalid-date"}]`,
	} {
		if err := os.WriteFile(filepath.Join(agg, fmt.Sprintf("UDSFile_%d.json", i+1)), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := (&StepsImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: user, Source: NewDirSource(dir)})
	if err != nil || res.Imported != 1 || !slices.Equal(res.Errors, []string{
		"health uds file 1 record 1: database error",
		"health uds file 2 record 1: database error",
	}) {
		t.Fatalf("health result: %+v %v", res, err)
	}
	for i, want := range []string{"some records failed", "database error"} {
		var reason string
		if err := db.Pool.QueryRow(t.Context(), `SELECT error_msg FROM import_log WHERE user_id = $1 AND filename = '' AND status = 'error' ORDER BY created_at OFFSET $2 LIMIT 1`, user, i).Scan(&reason); err != nil || reason != want {
			t.Errorf("summary %d: reason=%q, want %q, err=%v", i+1, reason, want, err)
		}
	}
}

type controlledJSONSource struct {
	*DirSource
	read func() error
}

func (src controlledJSONSource) ReadJSON(_ string, _ any) error { return src.read() }

func TestGarminOversizedGearReported(t *testing.T) {
	dir := t.TempDir()
	writeGarminFitnessFile(t, dir, "private_gear.json", "[]")
	src := controlledJSONSource{NewDirSource(dir), func() error { return errors.New("file too large") }}
	registry := NewRegistry()
	registry.Register(&GearImporter{})
	report, err := registry.RunModules(t.Context(), nil, ImportParams{Source: src})
	if err != nil || !slices.Equal(report.Errors, []string{"gear/gear file 1 (json): file too large"}) {
		t.Fatalf("diagnostics: %v %v", report.Errors, err)
	}
	// A sparse file exercises the real directory limit without materializing
	// hundreds of MiB of fixture data.
	path := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness", "private_gear.json")
	if err := os.Truncate(path, maxReadJSONBytes+1); err != nil {
		t.Fatal(err)
	}
	report, err = registry.RunModules(t.Context(), nil, ImportParams{Source: NewDirSource(dir)})
	if err != nil || !slices.Equal(report.Errors, []string{"gear/gear file 1 (json): file too large"}) {
		t.Fatalf("oversized directory input: %v %v", report.Errors, err)
	}
}

type cancelingCourseSource struct {
	*DirSource
	beforeOpen func()
}

func (src cancelingCourseSource) OpenContained(name string) (*os.File, error) {
	src.beforeOpen()
	return src.DirSource.OpenContained(name)
}

func TestGarminCourseCancellationDuringCount(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	dir := t.TempDir()
	routing := filepath.Join(dir, "DI-Connect-Routing")
	if err := os.MkdirAll(routing, 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"a_courses_1.json", "a_courses_2.json"} {
		if err := os.WriteFile(filepath.Join(routing, file), []byte("[]"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	src := cancelingCourseSource{NewDirSource(dir), func() { reads++; cancel() }}
	_, err := (&CoursesImporter{}).Import(ctx, ImportParams{DB: db, UserID: insertGarminProgressTestUser(t, db), Source: src, OnProgress: func(int, int, string) {}})
	if !errors.Is(err, context.Canceled) || reads != 1 {
		t.Fatalf("expected to stop after first file, reads=%d err=%v", reads, err)
	}
}

func TestGarminUnreadableFITReportedForMonitoringOnly(t *testing.T) {
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"synthetic.fit": []byte("bad FIT header")})
	db := &database.DB{Pool: testdb.Open(t)}
	reg := NewRegistry()
	reg.Register(&MonitoringFITImporter{})
	report, err := reg.RunModules(t.Context(), []string{"monitoring"}, ImportParams{DB: db, UserID: insertGarminProgressTestUser(t, db), Source: NewDirSource(dir)})
	if err != nil || !slices.Equal(report.Errors, []string{"monitoring/monitoring file 1 row 1 (fit): invalid format"}) {
		t.Fatalf("unreadable entry: %v %v", report.Errors, err)
	}
}

func TestGarminFailedWeightWritesReported(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	start := syntheticFixtureTimeMin
	entry := mesgdef.NewWeightScale(nil)
	entry.Timestamp, entry.Weight = start, 7000
	data, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(fitFileTypeWeight, start), entry.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"weight.fit": data})
	// A missing user causes every weight insert to violate its foreign key.
	result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), UserID: uuid.NewString(), DB: db, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 0 || !slices.Equal(result.Errors, []string{"monitoring file 1 row 1 (fit): database error"}) {
		t.Fatalf("result %+v, %v", result, err)
	}
}

func TestGarminRefreshesHistoricalMonitoringSamples(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	if err := EnsureMonitoringDailyCA(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	user := insertGarminProgressTestUser(t, db)
	data, err := os.ReadFile("testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"monitoring.fit": data})
	result, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{Source: NewDirSource(dir), UserID: user, DB: db, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 1 || len(result.Errors) > 0 {
		t.Fatalf("monitoring import: %+v %v", result, err)
	}
	var count int
	if err := db.Pool.QueryRow(ctx, "SELECT count(*) FROM health_monitoring_daily WHERE user_id=$1", user).Scan(&count); err != nil || count == 0 {
		t.Fatalf("daily rows: %d %v", count, err)
	}
}
