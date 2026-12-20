package garmin

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func TestReadZipEntryChecksCRC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "damaged.zip")
	writeActivityTestZip(t, path, [][2]string{{"track.gpx", "synthetic payload"}})
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	offset, err := zr.File[0].DataOffset()
	zr.Close()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte("X"), offset)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	damaged, err := OpenExportZIP(NewDirSource(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	defer damaged.Close()
	if _, err := readZipEntry(damaged.File[0]); !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("damaged member error = %v, want checksum error", err)
	}
}

func TestActivitiesImporterReadsEntriesWithEqualNames(t *testing.T) {
	db, userID := garminGearTestDB(t)
	svc := importer.NewService(db, nil, nil)
	t.Cleanup(svc.Close)
	dir := t.TempDir()
	uploads := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files")
	if err := os.MkdirAll(uploads, 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	writeActivityTestZip(t, filepath.Join(uploads, "UploadedFiles_0-_Part1.zip"), [][2]string{
		{"track.tcx", string(syntheticTCX("Biking", start))},
		{"track.tcx", string(syntheticTCX("Running", start.AddDate(0, 0, 1)))},
	})
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{DB: db, UserID: userID, Source: NewDirSource(dir), ImportService: svc})
	if err != nil || result.Imported != 2 {
		t.Fatalf("import = %+v, %v; want both entries", result, err)
	}
}

func writeActivityTestZip(t *testing.T, path string, entries [][2]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, entry := range entries {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: entry[0], Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
