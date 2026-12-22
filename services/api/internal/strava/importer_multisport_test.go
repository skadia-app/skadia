package strava

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type countingShadowFS struct {
	shadowfs.ShadowFS
	recordings atomic.Int32
}

func (c *countingShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, r io.Reader) (shadowfs.FileRecord, error) {
	if entry.FileType == "activity" {
		c.recordings.Add(1)
	}
	return c.ShadowFS.Put(ctx, entry, r)
}

// multisportFIT returns a recording with a cycling and a running leg.
func multisportFIT(t *testing.T, start time.Time, serial uint32) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.TimeCreated = start
	fileID.SerialNumber = serial
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for i, legSport := range []typedef.Sport{typedef.SportCycling, typedef.SportRunning} {
		at := start.Add(time.Duration(i) * 40 * time.Second)
		for s := range 3 {
			r := mesgdef.NewRecord(nil)
			r.Timestamp = at.Add(time.Duration(s) * 15 * time.Second)
			r.Distance = uint32(s * 5000)
			msgs = append(msgs, r.ToMesg(nil))
		}
		leg := mesgdef.NewSession(nil)
		leg.Sport = legSport
		leg.StartTime = at
		leg.Timestamp = at.Add(30 * time.Second)
		leg.TotalElapsedTime = 30000
		leg.TotalTimerTime = 30000
		leg.TotalDistance = 10000
		msgs = append(msgs, leg.ToMesg(nil))
	}
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMultisportRecordingTakesRowMetadata(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	const header = "Activity ID,Activity Date,Activity Name,Activity Type,Commute,Filename,Elapsed Time\n"
	for _, tc := range []struct {
		name, rows, title string
		commute           bool
	}{
		{"one row for the recording", `401,"Aug 10, 2025, 7:00:00 AM",Synthetic brick,Triathlon,true,activities/401.fit,70` + "\n", "Synthetic brick", true},
		{
			"one row per leg",
			`401,"Aug 10, 2025, 7:00:00 AM",Synthetic ride,Ride,true,activities/401.fit,30` + "\n" +
				`402,"Aug 10, 2025, 7:00:40 AM",Synthetic run,Run,false,activities/401.fit,30` + "\n",
			"Multisport", false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := insertStravaTestUser(t, db)
			storageDir := t.TempDir()
			fs := &countingShadowFS{ShadowFS: shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")}
			svc := importer.NewService(db, fs, nil)
			defer svc.Close()

			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "activities"), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string][]byte{
				"activities.csv":     []byte(header + tc.rows),
				"activities/401.fit": multisportFIT(t, time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC), 1),
			} {
				if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			params := ImportParams{
				Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc, ShadowFS: fs,
				Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip},
			}
			// The second import finds the recording and stores nothing.
			for i, imported := range []int{2, 0} {
				result, err := (&ActivitiesImporter{}).Import(t.Context(), params)
				if err != nil || len(result.Errors) != 0 || result.Imported != imported {
					t.Fatalf("import %d = %+v, error %v, want %d imported", i+1, result, err, imported)
				}
				if got := fs.recordings.Load(); got != 1 {
					t.Fatalf("recording stored %d times after import %d, want once", got, i+1)
				}
			}

			var title string
			var linked, commute bool
			var legs, legCommutes int
			if err := db.Pool.QueryRow(t.Context(), `
				SELECT p.title, p.file_id IS NOT NULL, p.is_commute, count(l.id), count(l.id) FILTER (WHERE l.is_commute)
				FROM activities p JOIN activities l ON l.parent_id = p.id
				WHERE p.user_id = $1 GROUP BY p.id`, userID).Scan(&title, &linked, &commute, &legs, &legCommutes); err != nil {
				t.Fatal(err)
			}
			if title != tc.title || !linked || commute != tc.commute || legs != 2 || (legCommutes == 2) != tc.commute {
				t.Fatalf("title=%q linked=%v commute=%v legs=%d leg commutes=%d, want %q, linked, commute=%v",
					title, linked, commute, legs, legCommutes, tc.title, tc.commute)
			}
		})
	}
}

func TestReplacedRecordingKeepsClearedCommute(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	storageDir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()
	start := time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC)
	hashes := map[string]bool{}
	commute := func() (parent bool) {
		t.Helper()
		var hash string
		if err := db.Pool.QueryRow(t.Context(), `SELECT is_commute, file_hash FROM activities WHERE user_id = $1 AND parent_id IS NULL`, userID).Scan(&parent, &hash); err != nil {
			t.Fatal(err)
		}
		hashes[hash] = true
		return parent
	}
	runImport := func(file []byte) {
		t.Helper()
		dir := t.TempDir()
		for name, content := range map[string][]byte{
			"activities.csv": []byte("Activity ID,Activity Date,Activity Type,Commute,Filename\n401,\"Aug 10, 2025, 7:00:00 AM\",Triathlon,true,401.fit\n"),
			"401.fit":        file,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{
			Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc, ShadowFS: fs,
			Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll},
		})
		if err != nil || len(result.Errors) != 0 {
			t.Fatalf("import = %+v, error %v", result, err)
		}
	}
	runImport(multisportFIT(t, start, 1))
	if !commute() {
		t.Fatal("imported recording is no commute")
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET is_commute = false WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	runImport(multisportFIT(t, start, 2))
	if commute() {
		t.Fatal("replacing the file brought the cleared commute flag back")
	}
	if len(hashes) != 2 {
		t.Fatal("the file was not replaced")
	}
}
