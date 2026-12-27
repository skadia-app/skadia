package migrations_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

type originalOwnerTestSeed struct {
	users []string
	files map[string]string
	acts  map[string]string
}

func seedOriginalOwnerTestData(t *testing.T, ctx context.Context, tx pgx.Tx) originalOwnerTestSeed {
	t.Helper()
	insertUser := func(tag string) string {
		uid := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source)
			VALUES ($1, $2, $3, true, 'test')`,
			uid, "mig-orig-"+tag+"-"+uid[:8], uid+"@example.invalid"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		return uid
	}
	insertFile := func(uid, fileType, status, hash string, parentType, parentID, replacedBy *string) string {
		fid := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO user_files (id, user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes, file_hash, status, parent_type, parent_id, replaced_by)
			VALUES ($1, $2, $3, 's3', $4, 'application/octet-stream', 'sample.fit', 32, NULLIF($5, ''), $6, $7, $8, $9)`,
			fid, uid, fileType, uid+"/"+fileType+"/"+fid+".fit", hash, status, parentType, parentID, replacedBy); err != nil {
			t.Fatalf("insert user_files: %v", err)
		}
		return fid
	}
	insertAct := func(uid string, parentID, fileID *string, fileHash string, createdAt time.Time) string {
		aid := uuid.NewString()
		start := time.Date(2026, 6, 10, 8, 0, 0, 0, time.UTC)
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, parent_id, file_id, file_hash, created_at)
			VALUES ($1, $2, 'cycling', $3, $4, $5, $6, NULLIF($7, ''), $8)`,
			aid, uid, start, start.Add(time.Hour), parentID, fileID, fileHash, createdAt); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		return aid
	}

	u1 := insertUser("u1")
	u2 := insertUser("u2")
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	ptActivity := "activity"

	// Linked archived file with two-way replaced_by (A <-> B) and 2-hop chain (C -> B -> A).
	fLoopA := insertFile(u1, "activity", "archived", "hash-loop-a", nil, nil, nil)
	fLoopB := insertFile(u1, "activity", "archived", "hash-loop-b", nil, nil, &fLoopA)
	fLoopC := insertFile(u1, "activity", "archived", "hash-loop-c", nil, nil, &fLoopB)
	if _, err := tx.Exec(ctx, `UPDATE user_files SET replaced_by = $2 WHERE id = $1`, fLoopA, fLoopB); err != nil {
		t.Fatal(err)
	}
	actLoop := insertAct(u1, nil, &fLoopA, "hash-loop-a", t0)

	// Two unlinked originals pointing to each other.
	fPairX := insertFile(u1, "activity", "archived", "hash-ul-x", nil, nil, nil)
	fPairY := insertFile(u1, "activity", "archived", "hash-ul-y", nil, nil, &fPairX)
	if _, err := tx.Exec(ctx, `UPDATE user_files SET replaced_by = $2 WHERE id = $1`, fPairX, fPairY); err != nil {
		t.Fatal(err)
	}

	// Shared linked original: whole recording wins before leg.
	fMultisport := insertFile(u1, "activity", "active", "hash-ms", nil, nil, nil)
	actMSParent := insertAct(u1, nil, &fMultisport, "hash-ms", t0.Add(2*time.Hour))
	_ = insertAct(u1, &actMSParent, &fMultisport, "hash-ms-leg", t0.Add(time.Hour))

	// Shared linked original between two top-level activities: earliest created_at wins.
	fSharedTop := insertFile(u1, "activity", "active", "hash-shared-top", nil, nil, nil)
	actEarly := insertAct(u1, nil, &fSharedTop, "hash-early", t0.Add(10*time.Minute))
	_ = insertAct(u1, nil, &fSharedTop, "hash-late", t0.Add(20*time.Minute))

	// Live owner is preserved even when another earlier activity also links to the file.
	actLiveOwner := insertAct(u1, nil, nil, "hash-live-owner", t0.Add(30*time.Minute))
	fKeepOwner := insertFile(u1, "activity", "archived", "hash-keep", &ptActivity, &actLiveOwner, &fLoopA)
	_ = insertAct(u1, nil, &fKeepOwner, "hash-earlier-linker", t0.Add(5*time.Minute))

	// Non-existent parent_id is replaced by the linked activity.
	absentActID := uuid.NewString()
	fAbsentOwner := insertFile(u1, "activity", "active", "hash-absent", &ptActivity, &absentActID, nil)
	actReal := insertAct(u1, nil, &fAbsentOwner, "hash-absent", t0.Add(40*time.Minute))

	// Unlinked original matching an activity's file_hash in the same account,
	// plus another account's unlinked original with the same hash.
	sharedHash := "hash-unlinked-match-" + uuid.NewString()
	actHashTarget := insertAct(u1, nil, nil, sharedHash, t0.Add(50*time.Minute))
	fHashMatch := insertFile(u1, "activity", "archived", sharedHash, nil, nil, nil)
	fHashPred := insertFile(u1, "activity", "archived", "hash-pred-of-hash-match", nil, nil, &fHashMatch)
	fOtherAccountSameHash := insertFile(u2, "activity", "archived", sharedHash, nil, nil, nil)

	// Non-original file types (media, edit) are untouched.
	fMedia := insertFile(u1, "media", "archived", sharedHash, nil, nil, &fLoopA)
	fEdit := insertFile(u1, "edit", "archived", sharedHash, nil, nil, nil)

	return originalOwnerTestSeed{
		users: []string{u1, u2},
		files: map[string]string{
			"loopA":        fLoopA,
			"loopB":        fLoopB,
			"loopC":        fLoopC,
			"pairX":        fPairX,
			"pairY":        fPairY,
			"multisport":   fMultisport,
			"sharedTop":    fSharedTop,
			"keepOwner":    fKeepOwner,
			"absentOwner":  fAbsentOwner,
			"hashMatch":    fHashMatch,
			"hashPred":     fHashPred,
			"otherAccount": fOtherAccountSameHash,
			"media":        fMedia,
			"edit":         fEdit,
		},
		acts: map[string]string{
			"loop":       actLoop,
			"msParent":   actMSParent,
			"early":      actEarly,
			"liveOwner":  actLiveOwner,
			"real":       actReal,
			"hashTarget": actHashTarget,
		},
	}
}

type fileOwnerSnapshot struct {
	parentType string
	parentID   string
	status     string
	replacedBy string
}

func readFileOwnerSnapshot(t *testing.T, ctx context.Context, tx pgx.Tx, fid string) (fileOwnerSnapshot, time.Time) {
	t.Helper()
	var snap fileOwnerSnapshot
	var updatedAt time.Time
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(parent_type, ''), COALESCE(parent_id::text, ''), status, COALESCE(replaced_by::text, ''), updated_at
		FROM user_files WHERE id = $1`, fid).Scan(
		&snap.parentType, &snap.parentID, &snap.status, &snap.replacedBy, &updatedAt,
	); err != nil {
		t.Fatalf("read file %s: %v", fid, err)
	}
	return snap, updatedAt
}

func TestMigration_ActivityOriginalOwners_RecordsAndIdempotency(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	upSQL := readMigrationSQL(t, "*_activity_original_owners.up.sql")
	downSQL := readMigrationSQL(t, "*_activity_original_owners.down.sql")

	seed := seedOriginalOwnerTestData(t, ctx, tx)

	// Run migration #1.
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("first migration run: %v", err)
	}

	expectedIndexes := []struct{ table, name string }{
		{"user_files", "idx_user_files_replaced_by"},
		{"activities", "idx_activities_file_id"},
		{"activities", "idx_activities_sidecar_file_id"},
	}
	for _, idx := range expectedIndexes {
		var indexExists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_indexes
				WHERE schemaname = current_schema() AND tablename = $1 AND indexname = $2
			)`, idx.table, idx.name).Scan(&indexExists); err != nil || !indexExists {
			t.Fatalf("%s on %s exists = %v, err = %v; want true", idx.name, idx.table, indexExists, err)
		}
	}

	want := map[string]fileOwnerSnapshot{
		"loopA":        {"activity", seed.acts["loop"], "active", ""},
		"loopB":        {"activity", seed.acts["loop"], "archived", seed.files["loopA"]},
		"loopC":        {"activity", seed.acts["loop"], "archived", seed.files["loopB"]},
		"pairX":        {"", "", "archived", seed.files["pairY"]},
		"pairY":        {"", "", "archived", seed.files["pairX"]},
		"multisport":   {"activity", seed.acts["msParent"], "active", ""},
		"sharedTop":    {"activity", seed.acts["early"], "active", ""},
		"keepOwner":    {"activity", seed.acts["liveOwner"], "active", ""},
		"absentOwner":  {"activity", seed.acts["real"], "active", ""},
		"hashMatch":    {"activity", seed.acts["hashTarget"], "archived", ""},
		"hashPred":     {"activity", seed.acts["hashTarget"], "archived", seed.files["hashMatch"]},
		"otherAccount": {"", "", "archived", ""},
		"media":        {"", "", "archived", seed.files["loopA"]},
		"edit":         {"", "", "archived", ""},
	}
	updAfterFirst := make(map[string]time.Time, len(want))
	for label, expected := range want {
		got, upd := readFileOwnerSnapshot(t, ctx, tx, seed.files[label])
		if got != expected {
			t.Errorf("%s: got %+v, want %+v", label, got, expected)
		}
		updAfterFirst[label] = upd
	}

	// Run migration #2 and verify strict idempotency (state and updated_at unchanged).
	if _, err := tx.Exec(ctx, upSQL); err != nil {
		t.Fatalf("second migration run: %v", err)
	}
	for label, fid := range seed.files {
		_, upd2 := readFileOwnerSnapshot(t, ctx, tx, fid)
		if !upd2.Equal(updAfterFirst[label]) {
			t.Errorf("%s: updated_at changed on second run (%v -> %v)", label, updAfterFirst[label], upd2)
		}
	}

	// Down migration drops the partial indexes cleanly.
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down migration: %v", err)
	}
	for _, idx := range expectedIndexes {
		var indexExists bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pg_indexes
				WHERE schemaname = current_schema() AND tablename = $1 AND indexname = $2
			)`, idx.table, idx.name).Scan(&indexExists); err != nil || indexExists {
			t.Fatalf("%s on %s after down = %v, err = %v; want false", idx.name, idx.table, indexExists, err)
		}
	}
}

func TestMigration_ActivityOriginalOwners_MatchesBackfillFunction(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	upSQL := readMigrationSQL(t, "*_activity_original_owners.up.sql")

	// Normalize dynamic UUIDs to symbolic labels so both runs can be compared directly.
	runAndNormalize := func(runFn func(tx pgx.Tx, seed originalOwnerTestSeed)) map[string]fileOwnerSnapshot {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)

		seed := seedOriginalOwnerTestData(t, ctx, tx)
		runFn(tx, seed)

		actLabel := make(map[string]string, len(seed.acts))
		for k, v := range seed.acts {
			actLabel[v] = "act:" + k
		}
		fileLabel := make(map[string]string, len(seed.files))
		for k, v := range seed.files {
			fileLabel[v] = "file:" + k
		}
		out := make(map[string]fileOwnerSnapshot, len(seed.files))
		for label, fid := range seed.files {
			snap, _ := readFileOwnerSnapshot(t, ctx, tx, fid)
			if lbl, ok := actLabel[snap.parentID]; ok {
				snap.parentID = lbl
			}
			if lbl, ok := fileLabel[snap.replacedBy]; ok {
				snap.replacedBy = lbl
			}
			out[label] = snap
		}
		return out
	}

	fromMigration := runAndNormalize(func(tx pgx.Tx, _ originalOwnerTestSeed) {
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("run migration: %v", err)
		}
	})
	fromGoHelper := runAndNormalize(func(tx pgx.Tx, seed originalOwnerTestSeed) {
		for _, uid := range seed.users {
			if err := database.BackfillActivityOriginalOwnersTx(ctx, tx, uid); err != nil {
				t.Fatalf("BackfillActivityOriginalOwnersTx(%s): %v", uid, err)
			}
		}
	})

	if !reflect.DeepEqual(fromMigration, fromGoHelper) {
		t.Fatalf("migration and Go backfill results differ:\nmigration: %+v\ngo helper: %+v", fromMigration, fromGoHelper)
	}
}
