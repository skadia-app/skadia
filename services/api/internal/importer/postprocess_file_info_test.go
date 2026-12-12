package importer

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func postProcessFileInfoData(start time.Time) *model.ActivityData {
	streams := make([]model.StreamPoint, 10)
	for i := range streams {
		hr := int16(120)
		streams[i] = model.StreamPoint{Time: start.Add(time.Duration(i) * time.Second), HeartRate: &hr}
	}
	return &model.ActivityData{
		SportType:    "cycling",
		StartedAt:    start,
		EndedAt:      start.Add(10 * time.Second),
		ElapsedTimeS: 10,
		Streams:      streams,
	}
}

func readActivityFileInfo(t *testing.T, ctx context.Context, db *database.DB, activityID string) (format, filename string) {
	t.Helper()
	if err := db.Pool.QueryRow(ctx,
		`SELECT COALESCE(original_file_format, ''), COALESCE(original_filename, '') FROM activities WHERE id = $1`,
		activityID,
	).Scan(&format, &filename); err != nil {
		t.Fatalf("read file info: %v", err)
	}
	return format, filename
}

// TestPostProcess_DuplicateWithoutStoredFileKeepsOriginalFileInfo covers a
// platform sync that matches an existing activity and re-runs PostProcess
// without storing its own file: the stored original's format and filename
// must survive, so a later reprocess parses the stored file correctly.
func TestPostProcess_DuplicateWithoutStoredFileKeepsOriginalFileInfo(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	svc := &Service{DB: db}

	start := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	userID, activityID := insertImporterTestUserAndActivity(t, ctx, db, start, "Stored FIT Ride", "hash-"+uuid.NewString())

	var fileID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
		VALUES ($1, 'activity', 's3', $2, 'application/octet-stream', 'synthetic_ride.fit', 64)
		RETURNING id`, userID, userID+"/activities/"+uuid.NewString()+".fit").Scan(&fileID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE activities SET file_id = $2, original_file_format = 'fit', original_filename = 'synthetic_ride.fit'
		WHERE id = $1`, activityID, fileID); err != nil {
		t.Fatalf("link stored original: %v", err)
	}

	if err := svc.PostProcess(ctx, userID, activityID, postProcessFileInfoData(start), "", "gpx", "900001.gpx"); err != nil {
		t.Fatalf("PostProcess: %v", err)
	}

	format, filename := readActivityFileInfo(t, ctx, db, activityID)
	if format != "fit" || filename != "synthetic_ride.fit" {
		t.Fatalf("file info = (%q, %q), want (fit, synthetic_ride.fit): stored original was relabeled", format, filename)
	}
}

// TestPostProcess_WithoutStoredFileRecordsFileInfo keeps the behaviour for
// activities that have no stored original: format and filename are recorded.
func TestPostProcess_WithoutStoredFileRecordsFileInfo(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	svc := &Service{DB: db}

	start := time.Date(2026, 5, 2, 8, 0, 0, 0, time.UTC)
	userID, activityID := insertImporterTestUserAndActivity(t, ctx, db, start, "Unstored Ride", "hash-"+uuid.NewString())

	if err := svc.PostProcess(ctx, userID, activityID, postProcessFileInfoData(start), "", "gpx", "900002.gpx"); err != nil {
		t.Fatalf("PostProcess: %v", err)
	}

	format, filename := readActivityFileInfo(t, ctx, db, activityID)
	if format != "gpx" || filename != "900002.gpx" {
		t.Fatalf("file info = (%q, %q), want (gpx, 900002.gpx)", format, filename)
	}
}

// A track may enrich an existing activity without replacing its stored JSON.
// Reprocessing still needs the format of the file that the activity owns.
func TestPostProcessTrackKeepsStoredSidecar(t *testing.T) {
	for _, original := range []string{"manual", "strava_csv"} {
		t.Run(original, func(t *testing.T) {
			ctx := t.Context()
			db := &database.DB{Pool: testdb.Open(t)}
			start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
			userID, id := insertImporterTestUserAndActivity(t, ctx, db, start, "Sample", uuid.NewString())
			var fileID string
			if err := db.Pool.QueryRow(ctx, `INSERT INTO user_files(user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes)
    VALUES ($1,'activity','s3',$2,'application/json','sample.json',64) RETURNING id`, userID, userID+"/"+uuid.NewString()+".json").Scan(&fileID); err != nil {
				t.Fatal(err)
			}
			if err := db.LinkActivityOriginalFile(ctx, id, fileID, original, "sample.json"); err != nil {
				t.Fatal(err)
			}
			svc := &Service{DB: db}
			if err := svc.PostProcess(ctx, userID, id, postProcessFileInfoData(start), "", "fit", "track.fit"); err != nil {
				t.Fatal(err)
			}
			var stored string
			if err := db.Pool.QueryRow(ctx, "SELECT file_id FROM activities WHERE user_id=$1 AND id=$2", userID, id).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if format, name := readActivityFileInfo(t, ctx, db, id); stored != fileID || format != original || name != "sample.json" {
				t.Fatalf("file changed: %q, %q, %q", stored, format, name)
			}
		})
	}
}

func TestPostProcessInvalidOriginalPreservesTrack(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	start := time.Date(2026, 5, 8, 8, 0, 0, 0, time.UTC)
	uid, id := insertImporterTestUserAndActivity(t, ctx, db, start, "Existing ride", uuid.NewString())
	if err := db.InsertTrack(ctx, id, []model.TrackPoint{{Lat: 1, Lng: 1}, {Lat: 1.1, Lng: 1.1}}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: db, ShadowFS: struct{ shadowfs.ShadowFS }{}}
	err := svc.PostProcess(ctx, uid, id, postProcessFileInfoData(start), "invalid-uuid", "fit", "replacement.fit")
	if err == nil {
		t.Fatal("invalid original should fail")
	}
	var count int
	if err := db.Pool.QueryRow(ctx, "SELECT point_count FROM activity_tracks WHERE activity_id=$1", id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("existing track not preserved: %d %v", count, err)
	}
}
