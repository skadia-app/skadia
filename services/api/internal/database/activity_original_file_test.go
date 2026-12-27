package database

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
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

func TestLinkActivityOriginalFileRecordsOwnersAndActivates(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}

	insertUser := func() string {
		var uid string
		name := "orig-owner-" + uuid.NewString()
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO users (username, email, registration_source)
			VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&uid); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })
		return uid
	}
	insertFile := func(uid, fileType, status string, parentType, parentID, replacedBy *string) string {
		var fid string
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes, status, parent_type, parent_id, replaced_by)
			VALUES ($1, $2, 's3', $3, 'application/octet-stream', 'synthetic.fit', 64, $4, $5, $6, $7)
			RETURNING id`, uid, fileType, uid+"/"+fileType+"/"+uuid.NewString()+".fit", status, parentType, parentID, replacedBy).Scan(&fid); err != nil {
			t.Fatalf("insert file: %v", err)
		}
		return fid
	}
	insertAct := func(uid string) string {
		var aid string
		start := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, file_hash)
			VALUES ($1, 'cycling', $2, $3, $4) RETURNING id`, uid, start, start.Add(time.Minute), "h-"+uuid.NewString()).Scan(&aid); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		return aid
	}
	readFile := func(fid string) (parentType, parentID, status, replacedBy string) {
		if err := db.Pool.QueryRow(ctx, `
			SELECT COALESCE(parent_type, ''), COALESCE(parent_id::text, ''), status, COALESCE(replaced_by::text, '')
			FROM user_files WHERE id = $1`, fid).Scan(&parentType, &parentID, &status, &replacedBy); err != nil {
			t.Fatalf("read file %s: %v", fid, err)
		}
		return parentType, parentID, status, replacedBy
	}

	t.Run("records owner on both replaced and new original and activates re-linked file", func(t *testing.T) {
		uid := insertUser()
		actID := insertAct(uid)
		fileA := insertFile(uid, "activity", "active", nil, nil, nil)
		fileB := insertFile(uid, "activity", "active", nil, nil, nil)

		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileA, actID); err != nil {
			t.Fatal(err)
		}
		if err := db.LinkActivityOriginalFile(ctx, actID, fileB, "fit", "b.fit"); err != nil {
			t.Fatalf("link B: %v", err)
		}
		pTypeA, pIDA, statusA, _ := readFile(fileA)
		pTypeB, pIDB, statusB, repB := readFile(fileB)
		if pTypeA != "activity" || pIDA != actID || statusA != "active" {
			t.Errorf("replaced file A = (%q, %q, %q), want (activity, %s, active)", pTypeA, pIDA, statusA, actID)
		}
		if pTypeB != "activity" || pIDB != actID || statusB != "active" || repB != "" {
			t.Errorf("new file B = (%q, %q, %q, %q), want (activity, %s, active, '')", pTypeB, pIDB, statusB, repB, actID)
		}

		// Archive A pointing to B, then link A back: A becomes active with replaced_by cleared.
		if _, err := db.Pool.Exec(ctx, `UPDATE user_files SET status = 'archived', replaced_by = $2 WHERE id = $1`, fileA, fileB); err != nil {
			t.Fatal(err)
		}
		if err := db.LinkActivityOriginalFile(ctx, actID, fileA, "fit", "a.fit"); err != nil {
			t.Fatalf("re-link A: %v", err)
		}
		pTypeA, pIDA, statusA, repA := readFile(fileA)
		if pTypeA != "activity" || pIDA != actID || statusA != "active" || repA != "" {
			t.Errorf("re-linked file A = (%q, %q, %q, %q), want (activity, %s, active, '')", pTypeA, pIDA, statusA, repA, actID)
		}
	})

	t.Run("displaced shared original records surviving activity as owner", func(t *testing.T) {
		for _, startOwnedByReplacing := range []bool{false, true} {
			uid := insertUser()
			actX := insertAct(uid)
			actY := insertAct(uid)
			pt := "activity"
			var initType, initOwner *string
			if startOwnedByReplacing {
				initType, initOwner = &pt, &actX
			}
			fileF := insertFile(uid, "activity", "active", initType, initOwner, nil)
			fileG := insertFile(uid, "activity", "active", nil, nil, nil)
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = ANY($2::uuid[])`, fileF, []string{actX, actY}); err != nil {
				t.Fatal(err)
			}

			if err := db.LinkActivityOriginalFile(ctx, actX, fileG, "fit", "g.fit"); err != nil {
				t.Fatalf("relink X to G: %v", err)
			}
			pTypeF, pIDF, _, _ := readFile(fileF)
			pTypeG, pIDG, _, _ := readFile(fileG)
			if pTypeF != "activity" || pIDF != actY {
				t.Errorf("startOwned=%v: displaced F owner = (%q, %q), want (activity, %s)", startOwnedByReplacing, pTypeF, pIDF, actY)
			}
			if pTypeG != "activity" || pIDG != actX {
				t.Errorf("startOwned=%v: new G owner = (%q, %q), want (activity, %s)", startOwnedByReplacing, pTypeG, pIDG, actX)
			}
		}
	})

	t.Run("preserves another live owner and replaces absent owner", func(t *testing.T) {
		uid := insertUser()
		liveOwner := insertAct(uid)
		otherAct := insertAct(uid)
		pt := "activity"
		absentOwner := uuid.NewString()

		liveOwnedFile := insertFile(uid, "activity", "archived", &pt, &liveOwner, nil)
		absentOwnedFile := insertFile(uid, "activity", "archived", &pt, &absentOwner, nil)
		if _, err := db.Pool.Exec(ctx, `UPDATE user_files SET replaced_by = $2 WHERE id = $1`, liveOwnedFile, absentOwnedFile); err != nil {
			t.Fatal(err)
		}

		if err := db.LinkActivityOriginalFile(ctx, otherAct, liveOwnedFile, "fit", "shared.fit"); err != nil {
			t.Fatalf("link live-owned file: %v", err)
		}
		pType, pID, status, rep := readFile(liveOwnedFile)
		if pType != "activity" || pID != liveOwner || status != "active" || rep != "" {
			t.Errorf("live-owned file = (%q, %q, %q, %q), want owner %s preserved and active/unreplaced", pType, pID, status, rep, liveOwner)
		}

		if err := db.LinkActivityOriginalFile(ctx, otherAct, absentOwnedFile, "fit", "absent.fit"); err != nil {
			t.Fatalf("link absent-owned file: %v", err)
		}
		pType, pID, status, rep = readFile(absentOwnedFile)
		if pType != "activity" || pID != otherAct || status != "active" || rep != "" {
			t.Errorf("absent-owned file = (%q, %q, %q, %q), want owner %s and active/unreplaced", pType, pID, status, rep, otherAct)
		}
	})

	t.Run("does not modify another account or non-activity file types", func(t *testing.T) {
		uid1 := insertUser()
		uid2 := insertUser()
		act1 := insertAct(uid1)
		otherUserFile := insertFile(uid2, "activity", "archived", nil, nil, nil)
		mediaFile := insertFile(uid1, "media", "archived", nil, nil, nil)

		if err := db.LinkActivityOriginalFile(ctx, act1, otherUserFile, "fit", "x.fit"); err != nil {
			t.Fatalf("link cross-user file: %v", err)
		}
		if pType, pID, status, _ := readFile(otherUserFile); pType != "" || pID != "" || status != "archived" {
			t.Errorf("other user's file modified: (%q, %q, %q)", pType, pID, status)
		}

		if err := db.LinkActivityOriginalFile(ctx, act1, mediaFile, "fit", "m.jpg"); err != nil {
			t.Fatalf("link media file: %v", err)
		}
		if pType, pID, status, _ := readFile(mediaFile); pType != "" || pID != "" || status != "archived" {
			t.Errorf("media file modified: (%q, %q, %q)", pType, pID, status)
		}
	})

	t.Run("OnlyIfUnlinked skips already linked activity", func(t *testing.T) {
		uid := insertUser()
		actID := insertAct(uid)
		file1 := insertFile(uid, "activity", "active", nil, nil, nil)
		file2 := insertFile(uid, "activity", "archived", nil, nil, nil)

		linked, err := db.LinkActivityOriginalFileWithOptions(ctx, ActivityOriginalLink{
			UserID: uid, ActivityID: actID, FileID: file1, OnlyIfUnlinked: true,
		})
		if err != nil || !linked {
			t.Fatalf("first link: linked=%v err=%v", linked, err)
		}
		linked, err = db.LinkActivityOriginalFileWithOptions(ctx, ActivityOriginalLink{
			UserID: uid, ActivityID: actID, FileID: file2, OnlyIfUnlinked: true,
		})
		if err != nil || linked {
			t.Fatalf("second link: linked=%v err=%v, want false, nil", linked, err)
		}
		if pType, pID, status, _ := readFile(file2); pType != "" || pID != "" || status != "archived" {
			t.Errorf("unlinked file2 should be untouched, got (%q, %q, %q)", pType, pID, status)
		}
	})
}

func TestLinkActivityOriginalFileConcurrentSameFile(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}

	var uid string
	name := "conc-link-" + uuid.NewString()
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })

	start := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	var act1, act2, fileID string
	for _, dst := range []*string{&act1, &act2} {
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, file_hash)
			VALUES ($1, 'cycling', $2, $3, $4) RETURNING id`,
			uid, start, start.Add(time.Minute), "h-"+uuid.NewString()).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
		VALUES ($1, 'activity', 's3', $2, 'application/octet-stream', 'shared.fit', 64) RETURNING id`,
		uid, uid+"/activity/"+uuid.NewString()+".fit").Scan(&fileID); err != nil {
		t.Fatal(err)
	}

	const iterations = 60
	for i := range iterations {
		if _, err := db.Pool.Exec(ctx, `UPDATE activities SET file_id = NULL WHERE id = ANY($1::uuid[])`, []string{act1, act2}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE user_files SET parent_type = NULL, parent_id = NULL WHERE id = $1`, fileID); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, aid := range []string{act1, act2} {
			wg.Go(func() {
				<-ready
				errs <- db.LinkActivityOriginalFile(ctx, aid, fileID, "fit", "shared.fit")
			})
		}
		close(ready)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: concurrent link failed: %v", i, err)
			}
		}
	}
}

func TestLinkActivityOriginalFileGuards(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}

	var uid string
	name := "guard-link-" + uuid.NewString()
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })

	start := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	timer := 1800
	hash := "guard-hash-" + uuid.NewString()
	var actID, fileID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, timer_time_s, streams_rev, file_hash, original_file_format, original_filename)
		VALUES ($1, 'cycling', $2, $3, $4, 7, $5, 'gpx', 'initial.gpx') RETURNING id`,
		uid, start, end, timer, hash).Scan(&actID); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
		VALUES ($1, 'activity', 's3', $2, 'application/octet-stream', 'new.fit', 64) RETURNING id`,
		uid, uid+"/activity/"+uuid.NewString()+".fit").Scan(&fileID); err != nil {
		t.Fatal(err)
	}

	wrongRev := int64(8)
	goodRev := int64(7)
	wrongStart := start.Add(time.Second)
	wrongEnd := end.Add(time.Second)
	wrongTimer := 999
	wrongHash := "other-hash"

	var legID string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, parent_id)
		VALUES ($1, 'running', $2, $3, $4) RETURNING id`, uid, start, end, actID).Scan(&legID); err != nil {
		t.Fatal(err)
	}

	// Mismatched guards must refuse linking.
	cases := []struct {
		name string
		link ActivityOriginalLink
	}{
		{"wrong user", ActivityOriginalLink{UserID: uuid.NewString(), ActivityID: actID, FileID: fileID}},
		{"wrong streams_rev", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, RequireStreamsRev: &wrongRev}},
		{"wrong started_at", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, RequireStartedAt: &wrongStart}},
		{"wrong ended_at", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, RequireEndedAt: &wrongEnd}},
		{"wrong timer_time_s", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, CheckTimerTime: true, RequireTimerTimeS: &wrongTimer}},
		{"nil timer_time_s vs stored", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, CheckTimerTime: true, RequireTimerTimeS: nil}},
		{"wrong file_hash", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, RequireFileHash: &wrongHash}},
		{"child activity", ActivityOriginalLink{UserID: uid, ActivityID: legID, FileID: fileID, RequireNoParent: true}},
		{"not multisport", ActivityOriginalLink{UserID: uid, ActivityID: actID, FileID: fileID, RequireMultisport: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			linked, err := db.LinkActivityOriginalFileWithOptions(ctx, tc.link)
			if err != nil || linked {
				t.Fatalf("%s: linked=%v err=%v, want false, nil", tc.name, linked, err)
			}
		})
	}

	// Window-edited activity must be rejected when RequireUneditedWindow is true.
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		VALUES ($1, $2, $3, '{}'::jsonb)`, actID, uid, editor.AuditEditTrim); err != nil {
		t.Fatal(err)
	}
	linked, err := db.LinkActivityOriginalFileWithOptions(ctx, ActivityOriginalLink{
		UserID: uid, ActivityID: actID, FileID: fileID, RequireUneditedWindow: true,
	})
	if err != nil || linked {
		t.Fatalf("edited window: linked=%v err=%v, want false, nil", linked, err)
	}
	if _, err := db.Pool.Exec(ctx, `DELETE FROM activity_edits WHERE activity_id = $1`, actID); err != nil {
		t.Fatal(err)
	}

	// All matching guards succeed; OverwriteFileIdentity writes empty values verbatim.
	linked, err = db.LinkActivityOriginalFileWithOptions(ctx, ActivityOriginalLink{
		UserID:                uid,
		ActivityID:            actID,
		FileID:                fileID,
		Format:                "",
		Filename:              "",
		OverwriteFileIdentity: true,
		OnlyIfUnlinked:        true,
		RequireStreamsRev:     &goodRev,
		RequireStartedAt:      &start,
		RequireEndedAt:        &end,
		CheckTimerTime:        true,
		RequireTimerTimeS:     &timer,
		RequireFileHash:       &hash,
		RequireUneditedWindow: true,
	})
	if err != nil || !linked {
		t.Fatalf("matching guards: linked=%v err=%v, want true, nil", linked, err)
	}
	gotFile, gotFormat, gotName := readOriginalFileColumns(t, ctx, db, actID)
	if gotFile != fileID || gotFormat != "" || gotName != "" {
		t.Fatalf("OverwriteFileIdentity result = (%s, %q, %q), want (%s, '', '')", gotFile, gotFormat, gotName, fileID)
	}
}

func TestReplaceMultisportOriginalClearsEmptyFormatAndFilename(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}

	var uid string
	name := "ms-empty-" + uuid.NewString()
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid) })

	start := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	oldParentHash := "ms-old-" + uuid.NewString()
	newParentHash := "ms-new-" + uuid.NewString()
	oldLegHash := "leg-old-" + uuid.NewString()
	newLegHash := "leg-new-" + uuid.NewString()

	var parentID, file1, file2 string
	if err := db.Pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, file_hash, original_file_format, original_filename)
		VALUES ($1, 'multisport', $2, $3, $4, 'fit', 'initial.fit') RETURNING id`,
		uid, start, start.Add(time.Hour), oldParentHash).Scan(&parentID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, parent_id, file_hash)
		VALUES ($1, 'cycling', $2, $3, $4, $5)`,
		uid, start, start.Add(time.Hour), parentID, oldLegHash); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []*string{&file1, &file2} {
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
			VALUES ($1, 'activity', 's3', $2, 'application/octet-stream', 'ms.fit', 64) RETURNING id`,
			uid, uid+"/activity/"+uuid.NewString()+".fit").Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.LinkActivityOriginalFile(ctx, parentID, file1, "fit", "initial.fit"); err != nil {
		t.Fatal(err)
	}

	parent := &model.Activity{ID: parentID, UserID: uid, FileHash: &oldParentHash}
	if err := db.ReplaceMultisportOriginal(ctx, parent, newParentHash, file2, "", "", []string{oldLegHash}, []string{newLegHash}); err != nil {
		t.Fatalf("ReplaceMultisportOriginal: %v", err)
	}

	gotFile, gotFormat, gotName := readOriginalFileColumns(t, ctx, db, parentID)
	if gotFile != file2 || gotFormat != "" || gotName != "" {
		t.Fatalf("ReplaceMultisportOriginal = (%s, %q, %q), want (%s, '', '')", gotFile, gotFormat, gotName, file2)
	}
	for _, fid := range []string{file1, file2} {
		var pType, pID string
		if err := db.Pool.QueryRow(ctx, `SELECT COALESCE(parent_type, ''), COALESCE(parent_id::text, '') FROM user_files WHERE id = $1`, fid).Scan(&pType, &pID); err != nil {
			t.Fatal(err)
		}
		if pType != "activity" || pID != parentID {
			t.Errorf("file %s owner = (%q, %q), want (activity, %s)", fid, pType, pID, parentID)
		}
	}
}
