package strava

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	return twoSessionFIT(t, start, serial, false)
}

func twoSessionFIT(t *testing.T, start time.Time, serial uint32, profileChange bool) []byte {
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
		if profileChange && i == 1 {
			leg.Sport, leg.SubSport = typedef.SportCycling, typedef.SubSportMountain
		}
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

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMultisportRecordingTakesRowMetadata(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	const header = "Activity ID,Activity Date,Activity Name,Activity Type,Commute,Filename,Elapsed Time\n"
	for _, tc := range []struct {
		name, rows, title string
		imported          int
		commute           bool
		legCommutes       int
	}{
		{"one row for the recording", `401,"Aug 10, 2025, 7:00:00 AM",Synthetic brick,Triathlon,true,activities/401.fit.gz,70` + "\n", "Synthetic brick", 1, true, 2},
		{
			"one row per leg",
			`401,"Aug 10, 2025, 7:00:00 AM",Synthetic ride,Ride,true,activities/401.fit.gz,30` + "\n" +
				`402,"Aug 10, 2025, 7:00:40 AM",Synthetic run,Run,false,activities/401.fit.gz,30` + "\n",
			"Multisport", 2, false, 1,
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
				"activities.csv":        []byte(header + tc.rows),
				"activities/401.fit.gz": gzipped(t, multisportFIT(t, time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC), 1)),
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
			for i, imported := range []int{tc.imported, 0} {
				result, err := (&ActivitiesImporter{}).Import(t.Context(), params)
				if err != nil || len(result.Errors) != 0 || result.Imported != imported || result.Imported+result.Skipped != strings.Count(tc.rows, "\n") {
					t.Fatalf("import %d = %+v, error %v, want %d imported", i+1, result, err, imported)
				}
				if got := fs.recordings.Load(); got != 1 {
					t.Fatalf("recording stored %d times after import %d, want once", got, i+1)
				}
			}

			var title, fileName string
			var linked, commute bool
			var legs, legCommutes, legNames int
			if err := db.Pool.QueryRow(t.Context(), `
				SELECT p.title, p.original_filename, p.file_id IS NOT NULL, p.is_commute, count(l.id), count(l.id) FILTER (WHERE l.is_commute),
					count(l.id) FILTER (WHERE l.original_filename LIKE '401.fit%')
				FROM activities p JOIN activities l ON l.parent_id = p.id
				WHERE p.user_id = $1 GROUP BY p.id`, userID).Scan(&title, &fileName, &linked, &commute, &legs, &legCommutes, &legNames); err != nil {
				t.Fatal(err)
			}
			if fileName != "401.fit" || legNames != 2 {
				t.Errorf("file name = %q, legs named after it = %d, want 401.fit and 2", fileName, legNames)
			}
			if title != tc.title || !linked || commute != tc.commute || legs != 2 || legCommutes != tc.legCommutes {
				t.Fatalf("title=%q linked=%v commute=%v legs=%d leg commutes=%d, want %q, linked, commute=%v and %d leg commutes",
					title, linked, commute, legs, legCommutes, tc.title, tc.commute, tc.legCommutes)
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

// rideFIT returns a ride without positions, recorded by a device two hours
// ahead of UTC.
func rideFIT(t *testing.T, start time.Time, sub typedef.SubSport) []byte {
	t.Helper()
	return recordingFIT(t, start, typedef.SportCycling, sub)
}

func recordingFIT(t *testing.T, start time.Time, recorded typedef.Sport, sub typedef.SubSport) []byte {
	t.Helper()
	return slowingFIT(t, start, recorded, sub, 5000)
}

// slowingFIT covers 50 m in the first half and lastCm centimetres in the
// second one, 15 seconds each.
func slowingFIT(t *testing.T, start time.Time, recorded typedef.Sport, sub typedef.SubSport, lastCm uint32) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.TimeCreated = start
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for s, distance := range []uint32{0, 5000, 5000 + lastCm} {
		r := mesgdef.NewRecord(nil)
		r.Timestamp = start.Add(time.Duration(s) * 15 * time.Second)
		r.Distance = distance
		r.Speed = 3333 // mm/s
		if s == 2 {
			r.Speed = uint16(lastCm * 10 / 15)
		}
		r.HeartRate = uint8(120 + s)
		msgs = append(msgs, r.ToMesg(nil))
	}
	end := start.Add(30 * time.Second)
	session := mesgdef.NewSession(nil)
	session.Sport, session.SubSport = recorded, sub
	session.StartTime, session.Timestamp = start, end
	session.TotalElapsedTime, session.TotalTimerTime = 30000, 30000
	session.TotalDistance = 5000 + lastCm
	session.MaxHeartRate = 122
	activity := mesgdef.NewActivity(nil)
	activity.Timestamp, activity.LocalTimestamp = end, end.Add(2*time.Hour)
	activity.NumSessions = 1
	msgs = append(msgs, session.ToMesg(nil), activity.ToMesg(nil))
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRecordingBeforeCoarseRowDetails(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	storageDir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
	svc := importer.NewService(db, fs, nil)
	defer svc.Close()
	start := time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name, tags string
		sub        typedef.SubSport
		wantSub    string
		electric   bool
		question   string // subtype the queue offers for the export
	}{
		{"tag fills a plain recording", "offroad|riding", typedef.SubSportGeneric, "mountain", false, "none"},
		{"gravel recording", "offroad|riding", typedef.SubSportGravelCycling, "gravel_cycling", false, "none"},
		{"downhill recording", "offroad|riding", typedef.SubSportDownhill, "downhill", false, "none"},
		{"motor only in the tag", "e_riding", typedef.SubSportGeneric, "", true, "none"},
		{"motor in both", "e_riding", typedef.SubSportEBikeFitness, "", true, "none"},
		{"virtual recording", "offroad|riding", typedef.SubSportVirtualActivity, "mountain", false, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := insertStravaTestUser(t, db)
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "activities"), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string][]byte{
				"activities.csv": []byte("Activity ID,Activity Date,Activity Type,Max Heart Rate,Filename,Max Heart Rate,Tag\n" +
					`401,"Aug 10, 2025, 7:00:00 AM",Ride,190,activities/401.fit.gz,,` + tc.tags + "\n"),
				"activities/401.fit.gz": gzipped(t, rideFIT(t, start, tc.sub)),
			} {
				if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{
				Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc, ShadowFS: fs,
			})
			if err != nil || len(result.Errors) != 0 || result.Imported != 1 {
				t.Fatalf("import = %+v, error %v", result, err)
			}
			var sub, fileName, timezone, question string
			var electric bool
			var maxHR int
			if err := db.Pool.QueryRow(t.Context(), `SELECT COALESCE(sub_type, ''), is_electric, max_heart_rate, original_filename, COALESCE(timezone, ''),
				COALESCE((SELECT q.metadata->>'platform_sub_type' FROM import_queue q WHERE q.user_id = a.user_id), 'none')
				FROM activities a WHERE user_id = $1`, userID).Scan(&sub, &electric, &maxHR, &fileName, &timezone, &question); err != nil {
				t.Fatal(err)
			}
			if sub != tc.wantSub || electric != tc.electric || question != tc.question {
				t.Errorf("subtype %q, electric %v, question %q; want %q, %v and %q", sub, electric, question, tc.wantSub, tc.electric, tc.question)
			}
			if timezone != "+02:00" {
				t.Errorf("time zone %q, want that of the device", timezone)
			}
			if maxHR != 122 || fileName != "401.fit" {
				t.Errorf("maximum heart rate %d, file %q, want the recorded 122 and 401.fit", maxHR, fileName)
			}
		})
	}
}
