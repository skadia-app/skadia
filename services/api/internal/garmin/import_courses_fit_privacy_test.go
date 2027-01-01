package garmin

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/muktihari/fit/proto"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestGarminImportUnknownFITSkipped(t *testing.T) {
	data, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(0, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, map[string][]byte{"unknown.fit": data})
	src := NewDirSource(dir)
	if available, count, err := (&ActivitiesImporter{}).Detect(src); err != nil || available || count != 0 {
		t.Errorf("unknown FIT: available=%v count=%d err=%v", available, count, err)
	}
	writeGarminActivitiesZip(t, dir, map[string][]byte{"unknown.fit": data, "unreadable.fit": []byte("bad FIT header")})
	if available, count, err := (&ActivitiesImporter{}).Detect(src); err != nil || !available || count != 1 {
		t.Errorf("mixed FIT: available=%v count=%d err=%v", available, count, err)
	}
}

func TestGarminImportCourseStreaming(t *testing.T) {
	dir := t.TempDir()
	routing := filepath.Join(dir, "DI-Connect-Routing")
	if err := os.MkdirAll(routing, 0700); err != nil {
		t.Fatal(err)
	}
	for f, body := range map[string]string{
		"a_courses_1.json": `[{"courseId":1},{"courseId":2}]`,
		"a_courses_2.json": `[{"courseId":3},{"geoPoints":[{"latitude":"bad"}]}]`,
		"a_courses_3.json": `[{"courseId":4}] []`,
		"a_courses_4.json": `[]`,
	} {
		if err := os.WriteFile(filepath.Join(routing, f), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Truncate(filepath.Join(routing, "a_courses_4.json"), maxReadJSONBytes+1); err != nil {
		t.Fatal(err)
	}
	src := controlledJSONSource{NewDirSource(dir), func() error { t.Fatal("materialized complete courses file"); return nil }}
	if ok, n, err := (&CoursesImporter{}).Detect(src); err == nil || !ok || n != 2 {
		t.Fatalf("detection %v %d %v", ok, n, err)
	}
	db := &database.DB{Pool: testdb.Open(t)}
	progress := 0
	res, err := (&CoursesImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: insertGarminProgressTestUser(t, db), Source: src, OnProgress: func(current, total int, _ string) {
		progress++
		if current != progress || total != 2 {
			t.Errorf("progress %d/%d", current, total)
		}
	}})
	if err != nil || res.Skipped != 2 || progress != 2 || len(res.Errors) != 3 || res.Errors[2] != "courses file 4 (json): file too large" {
		t.Fatalf("result=%+v progress=%d err=%v", res, progress, err)
	}
}

func TestCourseReplacementRejectedBeforeFirstWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "courses.json")
	if err := os.WriteFile(path, []byte(`[{"courseId":1}]`), 0600); err != nil {
		t.Fatal(err)
	}
	src := NewDirSource(dir)
	total, checked := countCourses(t.Context(), src, []string{"courses.json"})
	if total != 1 || checked[0].err != nil {
		t.Fatalf("validation: %v", checked[0].err)
	}
	if err := os.WriteFile(path, []byte(`[{"courseId":2}]`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := readCourseFile(t.Context(), src, "courses.json", checked[0].digest, func(GarminCourse) { t.Fatal("imported replaced course") })
	if err == nil {
		t.Fatal("replacement went undetected")
	}
}

func TestUnreadableArchiveDoesNotStartMonitoringWrites(t *testing.T) {
	dir := t.TempDir()
	writeGarminActivitiesZip(t, dir, nil)
	src := NewDirSource(dir)
	files, err := src.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil || len(files) != 1 {
		t.Fatalf("archives: %v %v", files, err)
	}
	if err := os.WriteFile(filepath.Join(dir, files[0]), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	m := &MonitoringFITImporter{}
	if ok, count, err := m.Detect(src); !ok || count != 0 || err == nil {
		t.Fatalf("detection %v %d %v", ok, count, err)
	}
	// No database is required even if monitoring was explicitly selected.
	result, err := m.Import(t.Context(), ImportParams{Source: src, OnProgress: func(int, int, string) {}})
	if err != nil || result.Imported != 0 || len(result.Errors) != 1 || result.Errors[0] != "monitoring file 1 (zip): invalid archive" {
		t.Fatalf("result %+v, %v", result, err)
	}
}
