package strava

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type unavailableStorage struct{ shadowfs.ShadowFS }

func (unavailableStorage) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, errors.New("storage unavailable")
}

func TestActivityStorageFailureRemainsRetryable(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertStravaTestUser(t, db)
	svc := importer.NewService(db, unavailableStorage{}, nil)
	defer svc.Close()
	src := memorySource{files: map[string][][]string{"activities.csv": {
		{"", "Aktivitäts-ID", "Aktivitätsdatum", "Aktivitätsart", "Name der Aktivität", "Dateiname", "Verstrichene Zeit"},
		{"", "123", "13.08.2019, 09:54:21", "Ride", "Test ride", "", "123"},
	}}}
	params := ImportParams{Source: src, DB: db, UserID: user, ImportService: svc, ShadowFS: unavailableStorage{}, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}
	for range 2 {
		result, err := (&ActivitiesImporter{}).Import(t.Context(), params)
		if err != nil || len(result.Errors) != 1 || result.Skipped != 0 || result.Imported != 0 {
			t.Fatalf("expected storage failure, got %+v: %v", result, err)
		}
		var total, pending int
		if err := db.Pool.QueryRow(t.Context(), `SELECT count(*), count(import_pending_hash) FROM activities WHERE user_id=$1`, user).Scan(&total, &pending); err != nil || total != 1 || pending != 1 {
			t.Fatalf("total=%d pending=%d err=%v", total, pending, err)
		}
	}
}
