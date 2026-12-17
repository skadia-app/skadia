package strava

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestBuildStravaCSVSourceFileSeparatesImportAndContentHashes(t *testing.T) {
	started := time.Date(2019, 8, 13, 9, 0, 0, 0, time.UTC)
	identitySum := sha256.Sum256([]byte("strava_csv|101|2019-08-13T09:00:00Z"))
	wantIdentity := hex.EncodeToString(identitySum[:])
	var previousContentHash string
	for _, sport := range []string{"generic", "cycling"} {
		file, err := buildStravaCSVSourceFile("synthetic-user", 101, &model.ActivityData{SportType: sport, StartedAt: started}, "Synthetic ride", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		contentSum := sha256.Sum256(file.data)
		wantContent := hex.EncodeToString(contentSum[:])
		if file.hash != wantIdentity {
			t.Errorf("import identity = %s, want %s", file.hash, wantIdentity)
		}
		if file.entry.FileHash != wantContent {
			t.Errorf("storage hash = %s, want actual JSON digest %s", file.entry.FileHash, wantContent)
		}
		if wantContent == previousContentHash {
			t.Fatal("different sport data must change stored content hash")
		}
		previousContentHash = wantContent
	}
}

type unavailableCSVStorage struct{ shadowfs.ShadowFS }

func (unavailableCSVStorage) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, errors.New("synthetic storage outage")
}

func TestActivitiesImportCSVStorageRetryKeepsIdentity(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1,$2,$3,true,'test')`, userID, "csv-"+userID, userID+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Error(err)
		}
	})
	dir := t.TempDir()
	csvPath := filepath.Join(dir, "activities.csv")
	const csvData = ",Activity ID,Activity Date,Activity Type,Activity Name,Filename,Elapsed Time\n,101,\"13.08.2019, 09:00:00\",Ride,Synthetic ride,,3600\n"
	if err := os.WriteFile(csvPath, []byte(csvData), 0600); err != nil {
		t.Fatal(err)
	}
	storageDir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()
	params := ImportParams{Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc, ShadowFS: unavailableCSVStorage{fs}, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
	result, err := (&ActivitiesImporter{}).Import(t.Context(), params)
	if err != nil || len(result.Errors) != 1 || result.Imported != 0 {
		t.Fatalf("outage: %+v, %v", result, err)
	}
	identitySum := sha256.Sum256([]byte("strava_csv|101|2019-08-13T09:00:00Z"))
	identity := hex.EncodeToString(identitySum[:])
	var activityID, pending string
	if err := db.Pool.QueryRow(t.Context(), `SELECT id, import_pending_hash FROM activities WHERE user_id=$1`, userID).Scan(&activityID, &pending); err != nil {
		t.Fatal(err)
	}
	if pending != identity {
		t.Fatalf("pending identity = %s, want %s", pending, identity)
	}
	params.ShadowFS = fs
	result, err = (&ActivitiesImporter{}).Import(t.Context(), params)
	if err != nil || len(result.Errors) != 0 || result.Imported != 1 || result.Skipped != 0 {
		t.Fatalf("retry: %+v, %v", result, err)
	}
	var completedID, storedIdentity, fileID string
	var stillPending *string
	if err := db.Pool.QueryRow(t.Context(), `SELECT id, file_hash, file_id, import_pending_hash FROM activities WHERE user_id=$1`, userID).Scan(&completedID, &storedIdentity, &fileID, &stillPending); err != nil {
		t.Fatal(err)
	}
	if completedID != activityID || storedIdentity != identity || stillPending != nil {
		t.Fatalf("completed identity changed: id=%s hash=%s pending=%v", completedID, storedIdentity, stillPending)
	}
	rc, err := fs.Get(t.Context(), userID, fileID)
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	contentSum := sha256.Sum256(content)
	var registeredHash string
	if err := db.Pool.QueryRow(t.Context(), `SELECT file_hash FROM user_files WHERE id=$1 AND user_id=$2`, fileID, userID).Scan(&registeredHash); err != nil {
		t.Fatal(err)
	}
	if registeredHash != hex.EncodeToString(contentSum[:]) || registeredHash == identity {
		t.Fatalf("physical hash = %s, identity = %s", registeredHash, identity)
	}
	// A changed title does not create another recording or stored original.
	if err := os.WriteFile(csvPath, []byte(strings.Replace(csvData, "Synthetic ride", "Renamed ride", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = (&ActivitiesImporter{}).Import(t.Context(), params)
	if err != nil || len(result.Errors) != 0 || result.Imported != 0 || result.Skipped != 1 {
		t.Fatalf("replay: %+v, %v", result, err)
	}
	var activities, files int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE user_id=$1`, userID).Scan(&activities); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE user_id=$1 AND file_type='activity'`, userID).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if activities != 1 || files != 1 {
		t.Fatalf("replay created duplicates: activities=%d files=%d", activities, files)
	}
}
