package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// originalFileTestActivity inserts a user, one stored activity file and an
// activity labeled with format and filename but no file_id.
func originalFileTestActivity(t *testing.T, ctx context.Context, db *DB, format, filename string) (activityID, fileID string) {
	t.Helper()
	var userID string
	username := "original-file-" + uuid.NewString()
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
		VALUES ($1, 'activity', 's3', $2, 'application/octet-stream', 'synthetic.fit', 64)
		RETURNING id`, userID, userID+"/activities/"+uuid.NewString()+".fit").Scan(&fileID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	start := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, file_hash, original_file_format, original_filename)
		VALUES ($1, 'cycling', $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''))
		RETURNING id`, userID, start, start.Add(time.Minute), "hash-"+uuid.NewString(), format, filename).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID, fileID
}

func readOriginalFileColumns(t *testing.T, ctx context.Context, db *DB, activityID string) (fileID, format, filename string) {
	t.Helper()
	if err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(file_id::text, ''), COALESCE(original_file_format, ''), COALESCE(original_filename, '')
		FROM activities WHERE id = $1`, activityID).Scan(&fileID, &format, &filename); err != nil {
		t.Fatalf("read activity: %v", err)
	}
	return fileID, format, filename
}

func TestLinkActivityOriginalFile(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}

	t.Run("sets file, format and filename", func(t *testing.T) {
		activityID, fileID := originalFileTestActivity(t, ctx, db, "gpx", "old.gpx")
		if err := db.LinkActivityOriginalFile(ctx, activityID, fileID, "fit", "new.fit"); err != nil {
			t.Fatalf("link: %v", err)
		}
		gotFile, gotFormat, gotName := readOriginalFileColumns(t, ctx, db, activityID)
		if gotFile != fileID || gotFormat != "fit" || gotName != "new.fit" {
			t.Fatalf("got (%s, %q, %q), want (%s, fit, new.fit)", gotFile, gotFormat, gotName, fileID)
		}
	})

	t.Run("empty format and filename keep stored values", func(t *testing.T) {
		activityID, fileID := originalFileTestActivity(t, ctx, db, "fit", "kept.fit")
		if err := db.LinkActivityOriginalFile(ctx, activityID, fileID, "", ""); err != nil {
			t.Fatalf("link: %v", err)
		}
		gotFile, gotFormat, gotName := readOriginalFileColumns(t, ctx, db, activityID)
		if gotFile != fileID || gotFormat != "fit" || gotName != "kept.fit" {
			t.Fatalf("got (%s, %q, %q), want (%s, fit, kept.fit)", gotFile, gotFormat, gotName, fileID)
		}
	})

	t.Run("empty format with filename sets only filename", func(t *testing.T) {
		activityID, fileID := originalFileTestActivity(t, ctx, db, "tcx", "")
		if err := db.LinkActivityOriginalFile(ctx, activityID, fileID, "", "named.tcx"); err != nil {
			t.Fatalf("link: %v", err)
		}
		_, gotFormat, gotName := readOriginalFileColumns(t, ctx, db, activityID)
		if gotFormat != "tcx" || gotName != "named.tcx" {
			t.Fatalf("got (%q, %q), want (tcx, named.tcx)", gotFormat, gotName)
		}
	})
}

// The activities that were split off a recording follow its file, but not that
// of another recording.
func TestLinkActivityOriginalFileNamesItInTheSplits(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	source, fileID := originalFileTestActivity(t, t.Context(), db, "fit", "")
	other, _ := originalFileTestActivity(t, t.Context(), db, "fit", "")
	named := map[string]string{ // by the recording a split names
		`'source_activity_id', a.id, 'source_hash', a.file_hash`:            fileID,
		`'source_activity_id', a.id, 'source_hash', 'earlier'`:              "",
		`'source_activity_id', '` + other + `', 'source_hash', a.file_hash`: "",
	}
	edits := map[string]string{}
	for recording := range named {
		var id string
		if err := db.Pool.QueryRow(t.Context(), `
			INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
			SELECT id, user_id, 'split', jsonb_build_object('part', 2, `+recording+`) FROM activities a WHERE id = $1 RETURNING id`, source).Scan(&id); err != nil {
			t.Fatal(err)
		}
		edits[recording] = id
	}
	if err := db.LinkActivityOriginalFile(t.Context(), source, fileID, "", ""); err != nil {
		t.Fatal(err)
	}
	for recording, want := range named {
		var got string
		if err := db.Pool.QueryRow(t.Context(), `SELECT COALESCE(edit_data->>'source_file_id', '') FROM activity_edits WHERE id = $1`, edits[recording]).Scan(&got); err != nil || got != want {
			t.Errorf("%s: file %q, want %q, %v", recording, got, want, err)
		}
	}
}

func TestUpdateActivityFileInfoWithoutStoredFile(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}

	unstored, _ := originalFileTestActivity(t, ctx, db, "", "")
	if err := db.UpdateActivityFileInfoWithoutStoredFile(ctx, unstored, "gpx", "track.gpx"); err != nil {
		t.Fatalf("update unstored: %v", err)
	}
	if _, format, name := readOriginalFileColumns(t, ctx, db, unstored); format != "gpx" || name != "track.gpx" {
		t.Fatalf("unstored activity = (%q, %q), want (gpx, track.gpx)", format, name)
	}

	stored, fileID := originalFileTestActivity(t, ctx, db, "fit", "stored.fit")
	if err := db.LinkActivityOriginalFile(ctx, stored, fileID, "", ""); err != nil {
		t.Fatalf("link: %v", err)
	}
	if err := db.UpdateActivityFileInfoWithoutStoredFile(ctx, stored, "gpx", "900003.gpx"); err != nil {
		t.Fatalf("update stored: %v", err)
	}
	if _, format, name := readOriginalFileColumns(t, ctx, db, stored); format != "fit" || name != "stored.fit" {
		t.Fatalf("stored activity = (%q, %q), want (fit, stored.fit)", format, name)
	}
}
