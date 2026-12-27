package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type originalDeleteFixture struct {
	pool    *pgxpool.Pool
	db      *database.DB
	h       *Handler
	user    string
	dir     string
	backend shadowfs.StorageBackend
	target  string
}

func newOriginalDeleteFixture(t *testing.T, target string) originalDeleteFixture {
	t.Helper()
	pool := testdb.Open(t)
	user := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		user, "orig-del-"+user, user+"@example.invalid"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user)
	})

	dir := t.TempDir()
	backend := shadowfs.NewLocalBackend(dir)
	var local, s3 shadowfs.StorageBackend
	switch target {
	case "local":
		local = backend
	case "s3":
		s3 = backend
	default:
		t.Fatalf("unknown target backend %q", target)
	}
	fs := shadowfs.NewUnifiedShadowFS(pool, local, s3, target, dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "skadia-originals", "", "skadia-originals")
	db := &database.DB{Pool: pool}
	return originalDeleteFixture{
		pool:    pool,
		db:      db,
		h:       &Handler{DB: db, ShadowFS: fs},
		user:    user,
		dir:     dir,
		backend: backend,
		target:  target,
	}
}

func (f originalDeleteFixture) insertActivity(t *testing.T, userID, parentID, sportType, fileHash string) string {
	t.Helper()
	id := uuid.NewString()
	start := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, parent_id, file_hash)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, '')::uuid, NULLIF($7, ''))`,
		id, userID, sportType, start, start.Add(30*time.Minute), parentID, fileHash); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return id
}

// importOriginalVersion stores and links an activity original and archives
// any previous original.
func (f originalDeleteFixture) importOriginalVersion(t *testing.T, userID, activityID, prevFileID, filename string, content []byte) shadowfs.FileRecord {
	t.Helper()
	ctx := t.Context()
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])

	rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/octet-stream",
		FileName:    filename,
		SizeBytes:   int64(len(content)),
		FileHash:    hash,
		Tags: map[string]string{
			"year": "2026", "month": "06", "day": "15",
			"time": uuid.NewString()[:8], "sport": "cycling", "format": "fit",
		},
	}, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("ShadowFS.Put(%s): %v", filename, err)
	}
	if err := f.db.LinkActivityOriginalFile(ctx, activityID, rec.ID, "fit", filename); err != nil {
		t.Fatalf("LinkActivityOriginalFile(%s): %v", filename, err)
	}
	if prevFileID != "" && prevFileID != rec.ID {
		if err := f.h.ShadowFS.Archive(ctx, userID, prevFileID, rec.ID); err != nil {
			t.Fatalf("ShadowFS.Archive(%s -> %s): %v", prevFileID, rec.ID, err)
		}
	}
	return rec
}

func (f originalDeleteFixture) deleteSingle(t *testing.T, userID, activityID, sources string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/activities/" + activityID
	if sources != "" {
		target += "?sources=" + sources
	}
	req := httptest.NewRequest(http.MethodDelete, target, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", activityID)
	req = req.WithContext(context.WithValue(context.WithValue(t.Context(), chi.RouteCtxKey, route), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	f.h.DeleteActivity(rr, req)
	return rr
}

func (f originalDeleteFixture) deleteBulk(t *testing.T, userID string, ids ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities", bytes.NewReader(body))
	req = req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	f.h.DeleteActivities(rr, req)
	return rr
}

func (f originalDeleteFixture) revertFusion(t *testing.T, userID, mergedID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+mergedID+"/revert-fusion", nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", mergedID)
	req = req.WithContext(context.WithValue(context.WithValue(t.Context(), chi.RouteCtxKey, route), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	f.h.RevertFusion(rr, req)
	return rr
}

func (f originalDeleteFixture) countPhysicalFiles(t *testing.T) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(f.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			count++
		}
		return nil
	}); err != nil {
		t.Fatalf("walk storage dir: %v", err)
	}
	return count
}

func TestActivityDeleteRemovesOriginals(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		for _, replacements := range []int{0, 1, 2} {
			for _, mode := range []string{"single", "bulk", "revert_fusion"} {
				name := target + "/replacements=" + string(rune('0'+replacements)) + "/" + mode
				t.Run(name, func(t *testing.T) {
					f := newOriginalDeleteFixture(t, target)
					ctx := t.Context()

					actID := f.insertActivity(t, f.user, "", "cycling", "")
					if mode == "revert_fusion" {
						sourceID := f.insertActivity(t, f.user, "", "cycling", "")
						if _, err := f.pool.Exec(ctx, `
							INSERT INTO activity_fusion_memberships (user_id, merged_id, source_id, field_key)
							VALUES ($1, $2, $3, 'gps')`, f.user, actID, sourceID); err != nil {
							t.Fatalf("insert fusion membership: %v", err)
						}
					}

					var fileIDs []string
					var prevID string
					for v := range replacements + 1 {
						payload := []byte("synthetic-original-version-" + uuid.NewString())
						rec := f.importOriginalVersion(t, f.user, actID, prevID, "ride-v"+string(rune('0'+v))+".fit", payload)
						fileIDs = append(fileIDs, rec.ID)
						prevID = rec.ID
					}

					switch mode {
					case "single":
						rr := f.deleteSingle(t, f.user, actID, "")
						if rr.Code != http.StatusNoContent {
							t.Fatalf("single delete status=%d body=%s", rr.Code, rr.Body.String())
						}
					case "bulk":
						rr := f.deleteBulk(t, f.user, actID)
						if rr.Code != http.StatusOK {
							t.Fatalf("bulk delete status=%d body=%s", rr.Code, rr.Body.String())
						}
					case "revert_fusion":
						rr := f.revertFusion(t, f.user, actID)
						if rr.Code != http.StatusNoContent {
							t.Fatalf("revert fusion status=%d body=%s", rr.Code, rr.Body.String())
						}
					}

					var remainingRows int
					if err := f.pool.QueryRow(ctx, `
						SELECT COUNT(*) FROM user_files WHERE user_id = $1 AND id = ANY($2::uuid[])`,
						f.user, fileIDs).Scan(&remainingRows); err != nil {
						t.Fatalf("count user_files: %v", err)
					}
					if remainingRows != 0 {
						t.Errorf("remaining user_files rows = %d, want 0 (ids=%v)", remainingRows, fileIDs)
					}
					if remainingFiles := f.countPhysicalFiles(t); remainingFiles != 0 {
						t.Errorf("remaining physical files = %d, want 0", remainingFiles)
					}
				})
			}
		}
	}
}

func TestActivityDeleteRelinkedOriginal(t *testing.T) {
	t.Run("A then B then A reuses same S3 record", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "s3")
		ctx := t.Context()
		actID := f.insertActivity(t, f.user, "", "cycling", "")

		payloadA := []byte("synthetic-s3-payload-A-" + uuid.NewString())
		payloadB := []byte("synthetic-s3-payload-B-" + uuid.NewString())

		recA1 := f.importOriginalVersion(t, f.user, actID, "", "ride-a.fit", payloadA)
		recB := f.importOriginalVersion(t, f.user, actID, recA1.ID, "ride-b.fit", payloadB)
		recA2 := f.importOriginalVersion(t, f.user, actID, recB.ID, "ride-a.fit", payloadA)

		if recA2.ID != recA1.ID {
			t.Fatalf("expected S3 re-import of identical content to reuse record %s, got %s", recA1.ID, recA2.ID)
		}

		var linkedID, statusA string
		var replacedByA *string
		if err := f.pool.QueryRow(ctx, `SELECT COALESCE(file_id::text, '') FROM activities WHERE id = $1`, actID).Scan(&linkedID); err != nil {
			t.Fatalf("read activity file_id: %v", err)
		}
		if linkedID != recA1.ID {
			t.Fatalf("activity.file_id = %s, want %s", linkedID, recA1.ID)
		}
		if err := f.pool.QueryRow(ctx, `SELECT status, replaced_by::text FROM user_files WHERE id = $1`, recA1.ID).Scan(&statusA, &replacedByA); err != nil {
			t.Fatalf("read A status: %v", err)
		}
		if statusA != "active" || replacedByA != nil {
			t.Fatalf("file A after A->B->A: status=%q replaced_by=%v, want active / nil", statusA, replacedByA)
		}

		rr := f.deleteSingle(t, f.user, actID, "")
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
		}

		var remaining int
		if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, f.user).Scan(&remaining); err != nil {
			t.Fatalf("count user_files: %v", err)
		}
		if remaining != 0 {
			t.Errorf("remaining user_files = %d, want 0", remaining)
		}
		if files := f.countPhysicalFiles(t); files != 0 {
			t.Errorf("remaining S3 files = %d, want 0", files)
		}
	})

	t.Run("re-linked original pair", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "s3")
		ctx := t.Context()
		actID := f.insertActivity(t, f.user, "", "cycling", "")

		recA := f.importOriginalVersion(t, f.user, actID, "", "pair-a.fit", []byte("synthetic-pair-A-"+uuid.NewString()))
		recB := f.importOriginalVersion(t, f.user, actID, recA.ID, "pair-b.fit", []byte("synthetic-pair-B-"+uuid.NewString()))
		if _, err := f.pool.Exec(ctx, `
			UPDATE user_files SET parent_type = 'activity', parent_id = $1, status = 'archived', replaced_by = $3 WHERE id = $2`,
			actID, recA.ID, recB.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `
			UPDATE user_files SET parent_type = 'activity', parent_id = $1, status = 'archived', replaced_by = $3 WHERE id = $2`,
			actID, recB.ID, recA.ID); err != nil {
			t.Fatal(err)
		}

		rr := f.deleteSingle(t, f.user, actID, "")
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
		}
		var remaining int
		if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, f.user).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Errorf("remaining user_files = %d, want 0", remaining)
		}
		if files := f.countPhysicalFiles(t); files != 0 {
			t.Errorf("remaining physical files = %d, want 0", files)
		}
	})
}

func TestActivityDeleteSharedOriginal(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		for _, order := range []string{"owner_first", "other_first"} {
			t.Run("shared/"+target+"/"+order, func(t *testing.T) {
				f := newOriginalDeleteFixture(t, target)
				ctx := t.Context()

				ownerAct := f.insertActivity(t, f.user, "", "cycling", "")
				otherAct := f.insertActivity(t, f.user, "", "cycling", "")
				shared := f.importOriginalVersion(t, f.user, ownerAct, "", "shared.fit", []byte("synthetic-shared-"+uuid.NewString()))
				if err := f.db.LinkActivityOriginalFile(ctx, otherAct, shared.ID, "fit", "shared.fit"); err != nil {
					t.Fatalf("link second activity: %v", err)
				}

				var parentID string
				if err := f.pool.QueryRow(ctx, `SELECT COALESCE(parent_id::text, '') FROM user_files WHERE id = $1`, shared.ID).Scan(&parentID); err != nil {
					t.Fatal(err)
				}
				if parentID != ownerAct {
					t.Fatalf("shared file owner = %s, want %s", parentID, ownerAct)
				}

				first, second := ownerAct, otherAct
				if order == "other_first" {
					first, second = otherAct, ownerAct
				}

				rr := f.deleteSingle(t, f.user, first, "")
				if rr.Code != http.StatusNoContent {
					t.Fatalf("delete first status=%d body=%s", rr.Code, rr.Body.String())
				}
				var exists bool
				if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, shared.ID).Scan(&exists); err != nil || !exists {
					t.Fatalf("shared file exists after deleting first activity = %v, err = %v; want true", exists, err)
				}
				if files := f.countPhysicalFiles(t); files != 1 {
					t.Fatalf("physical files after deleting first activity = %d, want 1", files)
				}

				rr = f.deleteSingle(t, f.user, second, "")
				if rr.Code != http.StatusNoContent {
					t.Fatalf("delete second status=%d body=%s", rr.Code, rr.Body.String())
				}
				if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, shared.ID).Scan(&exists); err != nil || exists {
					t.Errorf("shared file exists after deleting last activity = %v, err = %v; want false", exists, err)
				}
				if files := f.countPhysicalFiles(t); files != 0 {
					t.Errorf("physical files after deleting last activity = %d, want 0", files)
				}
			})

			t.Run("shared_then_relinked/"+target+"/"+order, func(t *testing.T) {
				f := newOriginalDeleteFixture(t, target)
				ctx := t.Context()

				actX := f.insertActivity(t, f.user, "", "cycling", "")
				actY := f.insertActivity(t, f.user, "", "cycling", "")
				fileF := f.importOriginalVersion(t, f.user, actX, "", "f.fit", []byte("synthetic-shared-f-"+uuid.NewString()))
				if err := f.db.LinkActivityOriginalFile(ctx, actY, fileF.ID, "fit", "f.fit"); err != nil {
					t.Fatalf("link Y to F: %v", err)
				}

				// Relink X to G while Y still uses F (archiving F -> G).
				fileG := f.importOriginalVersion(t, f.user, actX, fileF.ID, "g.fit", []byte("synthetic-relinked-g-"+uuid.NewString()))

				var ownerF, ownerG string
				if err := f.pool.QueryRow(ctx, `SELECT COALESCE(parent_id::text, '') FROM user_files WHERE id = $1`, fileF.ID).Scan(&ownerF); err != nil {
					t.Fatal(err)
				}
				if err := f.pool.QueryRow(ctx, `SELECT COALESCE(parent_id::text, '') FROM user_files WHERE id = $1`, fileG.ID).Scan(&ownerG); err != nil {
					t.Fatal(err)
				}
				if ownerF != actY {
					t.Fatalf("displaced file F owner = %s, want surviving user %s", ownerF, actY)
				}
				if ownerG != actX {
					t.Fatalf("new file G owner = %s, want %s", ownerG, actX)
				}

				first, second := actX, actY
				survivingFile := fileF.ID
				if order == "other_first" {
					first, second = actY, actX
					survivingFile = fileG.ID
				}

				rr := f.deleteSingle(t, f.user, first, "")
				if rr.Code != http.StatusNoContent {
					t.Fatalf("delete first status=%d body=%s", rr.Code, rr.Body.String())
				}
				var count int
				var survExists bool
				if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, f.user).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, survivingFile).Scan(&survExists); err != nil {
					t.Fatal(err)
				}
				if count != 1 || !survExists {
					t.Fatalf("after first delete: count=%d survivingExists=%v, want 1 and true", count, survExists)
				}
				if files := f.countPhysicalFiles(t); files != 1 {
					t.Fatalf("physical files after first delete = %d, want 1", files)
				}

				rr = f.deleteSingle(t, f.user, second, "")
				if rr.Code != http.StatusNoContent {
					t.Fatalf("delete second status=%d body=%s", rr.Code, rr.Body.String())
				}
				if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, f.user).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Errorf("remaining user_files after deleting both activities = %d, want 0", count)
				}
				if files := f.countPhysicalFiles(t); files != 0 {
					t.Errorf("remaining physical files after deleting both activities = %d, want 0", files)
				}
			})
		}
	}
}

func TestActivityDeleteEarlierVersions(t *testing.T) {
	t.Run("removes earlier versions with null or absent parent", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "local")
		ctx := t.Context()

		actID := f.insertActivity(t, f.user, "", "cycling", "")
		f2 := f.importOriginalVersion(t, f.user, actID, "", "v2.fit", []byte("synthetic-chain-v2-"+uuid.NewString()))

		putEarlier := func(fileType, name, replacedBy string, absentParent bool) shadowfs.FileRecord {
			payload := []byte("synthetic-chain-" + name + "-" + uuid.NewString())
			sum := sha256.Sum256(payload)
			rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID: f.user, FileType: fileType, ContentType: "application/octet-stream",
				FileName: name, SizeBytes: int64(len(payload)), FileHash: hex.EncodeToString(sum[:]),
				Tags: map[string]string{"year": "2026", "month": "06", "day": "15", "time": uuid.NewString()[:8], "sport": "cycling", "title": name, "format": "fit"},
			}, bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			var pType, pID *string
			if absentParent {
				pt := "activity"
				pid := uuid.NewString()
				pType, pID = &pt, &pid
			}
			if _, err := f.pool.Exec(ctx, `
				UPDATE user_files SET parent_type = $3, parent_id = $4, status = 'archived', replaced_by = $2
				WHERE id = $1`, rec.ID, replacedBy, pType, pID); err != nil {
				t.Fatal(err)
			}
			return rec
		}

		// f1 carries a non-null parent_id whose activity does not exist; f0 has NULL parent_id.
		f1 := putEarlier("activity", "v1.fit", f2.ID, true)
		f0 := putEarlier("activity", "v0.fit", f1.ID, false)
		// A non-original file referencing f2 stays untouched.
		mediaRef := putEarlier("media", "snap.jpg", f2.ID, false)

		rr := f.deleteSingle(t, f.user, actID, "")
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
		}

		var origRemaining int
		if err := f.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM user_files WHERE id = ANY($1::uuid[])`,
			[]string{f0.ID, f1.ID, f2.ID}).Scan(&origRemaining); err != nil {
			t.Fatal(err)
		}
		if origRemaining != 0 {
			t.Errorf("remaining activity originals = %d, want 0", origRemaining)
		}
		var mediaExists bool
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, mediaRef.ID).Scan(&mediaExists); err != nil || !mediaExists {
			t.Errorf("unrelated media file exists = %v, err = %v; want true", mediaExists, err)
		}
	})

	t.Run("stops at earlier version linked by surviving activity", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "local")
		ctx := t.Context()

		deletedAct := f.insertActivity(t, f.user, "", "cycling", "")
		survivingAct := f.insertActivity(t, f.user, "", "cycling", "")

		f2 := f.importOriginalVersion(t, f.user, deletedAct, "", "v2.fit", []byte("synthetic-stop-v2-"+uuid.NewString()))

		putNoOwner := func(name, replacedBy string) shadowfs.FileRecord {
			payload := []byte("synthetic-stop-" + name + "-" + uuid.NewString())
			sum := sha256.Sum256(payload)
			rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID: f.user, FileType: "activity", ContentType: "application/octet-stream",
				FileName: name, SizeBytes: int64(len(payload)), FileHash: hex.EncodeToString(sum[:]),
				Tags: map[string]string{"year": "2026", "month": "06", "day": "15", "time": uuid.NewString()[:8], "sport": "cycling", "format": "fit"},
			}, bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(ctx, `
				UPDATE user_files SET parent_type = NULL, parent_id = NULL, status = 'archived', replaced_by = $2
				WHERE id = $1`, rec.ID, replacedBy); err != nil {
				t.Fatal(err)
			}
			return rec
		}

		// f0 -> f1 -> f2, and survivingAct links f1: the walk must stop at f1 and keep both f1 and f0.
		f1 := putNoOwner("v1.fit", f2.ID)
		f0 := putNoOwner("v0.fit", f1.ID)
		if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, f1.ID, survivingAct); err != nil {
			t.Fatal(err)
		}

		rr := f.deleteSingle(t, f.user, deletedAct, "")
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
		}

		var f2Exists bool
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, f2.ID).Scan(&f2Exists); err != nil || f2Exists {
			t.Errorf("deleted activity original f2 exists = %v, err = %v; want false", f2Exists, err)
		}
		var keptCount int
		if err := f.pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM user_files WHERE id = ANY($1::uuid[])`,
			[]string{f0.ID, f1.ID}).Scan(&keptCount); err != nil {
			t.Fatal(err)
		}
		if keptCount != 2 {
			t.Errorf("kept files before surviving link = %d, want 2 (both f1 and f0)", keptCount)
		}
	})
}

func TestActivityDeleteRechecksFileUnderLock(t *testing.T) {
	f := newOriginalDeleteFixture(t, "local")
	ctx := t.Context()

	deletedAct := f.insertActivity(t, f.user, "", "cycling", "")
	survivingAct := f.insertActivity(t, f.user, "", "cycling", "")
	orig := f.importOriginalVersion(t, f.user, deletedAct, "", "race.fit", []byte("synthetic-recheck-"+uuid.NewString()))

	fileIDs, err := f.h.collectBulkActivityFiles(ctx, f.pool, f.user, []string{deletedAct})
	if err != nil || len(fileIDs) != 1 || fileIDs[0] != orig.ID {
		t.Fatalf("collectBulkActivityFiles = %v, %v; want [%s]", fileIDs, err, orig.ID)
	}
	if _, err := f.db.DeleteSelectedActivities(ctx, f.user, []string{deletedAct}, []string{deletedAct}); err != nil {
		t.Fatalf("delete selected activity: %v", err)
	}

	// Simulate another request referencing the file right before deletion runs.
	// Intercept DeleteUnreferencedWithCleanup to attach the file after the outer
	// UnreferencedFileIDs pre-check and before the row-locked delete check.
	innerFS := f.h.ShadowFS.(interface {
		shadowfs.ShadowFS
		DeleteUnreferencedWithCleanup(context.Context, string, string) (bool, error)
	})
	f.h.ShadowFS = &reattachBeforeLockedDeleteFS{
		ShadowFS: innerFS,
		del:      innerFS.DeleteUnreferencedWithCleanup,
		before: func(ctx context.Context, fileID string) {
			if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id = $1 WHERE id = $2`, fileID, survivingAct); err != nil {
				t.Errorf("reattach file: %v", err)
			}
		},
	}

	pending := f.h.cleanupBulkActivityFiles(ctx, f.user, fileIDs)
	if pending {
		t.Errorf("cleanupPending = true, want false when re-referenced file is retained")
	}
	var exists bool
	if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, orig.ID).Scan(&exists); err != nil || !exists {
		t.Errorf("re-referenced file exists = %v, err = %v; want true", exists, err)
	}
	if files := f.countPhysicalFiles(t); files != 1 {
		t.Errorf("physical files = %d, want 1", files)
	}
}

type reattachBeforeLockedDeleteFS struct {
	shadowfs.ShadowFS
	del    func(context.Context, string, string) (bool, error)
	before func(context.Context, string)
}

func (fs *reattachBeforeLockedDeleteFS) DeleteUnreferencedWithCleanup(ctx context.Context, userID, fileID string) (bool, error) {
	fs.before(ctx, fileID)
	return fs.del(ctx, userID, fileID)
}

func TestActivityDeleteAfterImporterReplacement(t *testing.T) {
	f := newOriginalDeleteFixture(t, "local")
	ctx := t.Context()

	svc := importer.NewService(f.db, f.h.ShadowFS, nil)
	start := time.Date(2026, 6, 18, 7, 0, 0, 0, time.UTC)

	makeData := func(hash string, hr float64) *model.ActivityData {
		track := make([]model.TrackPoint, 12)
		streams := make([]model.StreamPoint, 12)
		for i := range 12 {
			lat := 10.0 + float64(i)*0.005
			lng := 10.0 + float64(i)*0.005
			dist := float64(i) * 1000.0
			track[i] = model.TrackPoint{Lat: lat, Lng: lng}
			streams[i] = model.StreamPoint{
				Time:      start.Add(time.Duration(i) * 2 * time.Minute),
				Lat:       &lat,
				Lng:       &lng,
				DistanceM: &dist,
				HeartRate: new(int16(hr)),
			}
		}
		return &model.ActivityData{
			SportType:    "cycling",
			StartedAt:    start,
			EndedAt:      start.Add(22 * time.Minute),
			ElapsedTimeS: 1320,
			MovingTimeS:  1320,
			DistanceM:    11000,
			AvgHeartRate: hr,
			HasGPS:       true,
			FileHash:     hash,
			FileFormat:   "fit",
			OriginalName: hash + ".fit",
			Source:       "upload",
			TrackPoints:  track,
			Streams:      streams,
		}
	}

	importOne := func(payload []byte, filename string, hr float64, strategy importer.ConflictStrategy) (string, string) {
		sum := sha256.Sum256(payload)
		hash := hex.EncodeToString(sum[:])
		data := makeData(hash, hr)
		res, err := svc.ProcessActivity(ctx, f.user, data, payload, importer.ImportMetadata{
			SourcePlatform:   "upload",
			ConflictStrategy: strategy,
		})
		if err != nil {
			t.Fatalf("ProcessActivity(%s): %v", filename, err)
		}
		if !res.ShouldPostProcess() {
			t.Fatalf("ProcessActivity(%s): status=%q did not request post-process", filename, res.Status)
		}
		rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID: f.user, FileType: "activity", ContentType: "application/octet-stream",
			FileName: filename, SizeBytes: int64(len(payload)), FileHash: hash,
			Tags: shadowfs.ActivitySchemaTags(shadowfs.ActivitySchemaTagsInput{
				Format: "fit", Source: "upload", StartedAt: start, SportType: "cycling",
			}),
		}, bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("Put(%s): %v", filename, err)
		}
		if err := svc.PostProcess(ctx, f.user, res.ActivityID, data, rec.ID, "fit", filename, importer.ArchivePreviousOriginal, res.Origin()); err != nil {
			t.Fatalf("PostProcess(%s): %v", filename, err)
		}
		return res.ActivityID, rec.ID
	}

	actID1, fileID1 := importOne([]byte("synthetic-import-v1-"+uuid.NewString()), "v1.fit", 135, importer.StrategyEnrichMissing)
	actID2, fileID2 := importOne([]byte("synthetic-import-v2-"+uuid.NewString()), "v2.fit", 145, importer.StrategyReplaceAll)
	if actID2 != actID1 {
		t.Fatalf("replacement created new activity %s instead of replacing %s", actID2, actID1)
	}

	var status1, owner1, rep1 string
	if err := f.pool.QueryRow(ctx, `
		SELECT status, COALESCE(parent_id::text, ''), COALESCE(replaced_by::text, '')
		FROM user_files WHERE id = $1`, fileID1).Scan(&status1, &owner1, &rep1); err != nil {
		t.Fatal(err)
	}
	if status1 != "archived" || owner1 != actID1 || rep1 != fileID2 {
		t.Fatalf("archived v1 = (%q, %q, %q), want (archived, %s, %s)", status1, owner1, rep1, actID1, fileID2)
	}

	rr := f.deleteSingle(t, f.user, actID1, "")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
	}
	var remaining int
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, f.user).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Errorf("remaining user_files = %d, want 0", remaining)
	}
	if files := f.countPhysicalFiles(t); files != 0 {
		t.Errorf("remaining physical files = %d, want 0", files)
	}
}

func TestActivityDeleteMultisportManualAndSplit(t *testing.T) {
	t.Run("multisport replacement and delete", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "local")
		ctx := t.Context()

		parentHash1 := "ms-hash-1-" + uuid.NewString()
		parentHash2 := "ms-hash-2-" + uuid.NewString()
		legHash1 := "leg-hash-1-" + uuid.NewString()
		legHash2 := "leg-hash-2-" + uuid.NewString()

		parentID := f.insertActivity(t, f.user, "", "multisport", parentHash1)
		_ = f.insertActivity(t, f.user, parentID, "cycling", legHash1)

		rec1 := f.importOriginalVersion(t, f.user, parentID, "", "ms-v1.fit", []byte("synthetic-ms-1-"+uuid.NewString()))

		payload2 := []byte("synthetic-ms-2-" + uuid.NewString())
		sum2 := sha256.Sum256(payload2)
		rec2, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID: f.user, FileType: "activity", ContentType: "application/octet-stream",
			FileName: "ms-v2.fit", SizeBytes: int64(len(payload2)), FileHash: hex.EncodeToString(sum2[:]),
			Tags: map[string]string{"year": "2026", "month": "06", "day": "15", "time": "ms2", "sport": "multisport", "format": "fit"},
		}, bytes.NewReader(payload2))
		if err != nil {
			t.Fatalf("put ms v2: %v", err)
		}

		parentAct := &model.Activity{ID: parentID, UserID: f.user, FileHash: &parentHash1}
		if err := f.db.ReplaceMultisportOriginal(ctx, parentAct, parentHash2, rec2.ID, "fit", "ms-v2.fit", []string{legHash1}, []string{legHash2}); err != nil {
			t.Fatalf("ReplaceMultisportOriginal: %v", err)
		}

		rr := f.deleteSingle(t, f.user, parentID, "delete")
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete multisport status=%d body=%s", rr.Code, rr.Body.String())
		}
		var remaining int
		if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = ANY($1::uuid[])`, []string{rec1.ID, rec2.ID}).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Errorf("remaining multisport originals = %d, want 0", remaining)
		}
		if files := f.countPhysicalFiles(t); files != 0 {
			t.Errorf("remaining physical files = %d, want 0", files)
		}
	})

	t.Run("manual activity records owner and deletes cleanly", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "local")
		ctx := t.Context()

		body := `{"sport_type":"running","title":"Manual test run","started_at":"2026-06-15T10:00:00Z","elapsed_time_s":1800,"distance_m":5000}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", strings.NewReader(body))
		req = req.WithContext(context.WithValue(ctx, middleware.UserIDKey, f.user))
		rr := httptest.NewRecorder()
		f.h.CreateManualActivity(rr, req)
		if rr.Code != http.StatusCreated {
			t.Fatalf("CreateManualActivity status=%d body=%s", rr.Code, rr.Body.String())
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.ID == "" {
			t.Fatalf("parse created manual activity: id=%q err=%v body=%s", created.ID, err, rr.Body.String())
		}

		var fileID, parentType, parentID string
		if err := f.pool.QueryRow(ctx, `
			SELECT f.id::text, COALESCE(f.parent_type, ''), COALESCE(f.parent_id::text, '')
			FROM activities a JOIN user_files f ON f.id = a.file_id
			WHERE a.id = $1`, created.ID).Scan(&fileID, &parentType, &parentID); err != nil {
			t.Fatalf("read manual file owner: %v", err)
		}
		if parentType != "activity" || parentID != created.ID {
			t.Fatalf("manual file owner = (%q, %q), want (activity, %s)", parentType, parentID, created.ID)
		}

		delRR := f.deleteSingle(t, f.user, created.ID, "")
		if delRR.Code != http.StatusNoContent {
			t.Fatalf("delete manual activity status=%d body=%s", delRR.Code, delRR.Body.String())
		}
		var remaining int
		if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = $1`, fileID).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Errorf("remaining manual file rows = %d, want 0", remaining)
		}
		if files := f.countPhysicalFiles(t); files != 0 {
			t.Errorf("remaining manual physical files = %d, want 0", files)
		}
	})

	t.Run("split recording deletes original when first part is deleted", func(t *testing.T) {
		f := newOriginalDeleteFixture(t, "local")
		ctx := t.Context()

		hash := "split-hash-" + uuid.NewString()
		firstID := f.insertActivity(t, f.user, "", "cycling", hash)
		secondID := f.insertActivity(t, f.user, "", "cycling", "")
		rec := f.importOriginalVersion(t, f.user, firstID, "", "split.fit", []byte("synthetic-split-"+uuid.NewString()))
		if _, err := f.pool.Exec(ctx, `
			INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
			VALUES ($1, $2, $3, jsonb_build_object('part', 2, 'source_activity_id', $4::text, 'source_hash', $5::text, 'source_file_id', $6::text))`,
			secondID, f.user, editor.AuditEditSplit, firstID, hash, rec.ID); err != nil {
			t.Fatal(err)
		}

		rr := f.deleteSingle(t, f.user, firstID, "")
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete first split part status=%d body=%s", rr.Code, rr.Body.String())
		}
		var remaining int
		if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = $1`, rec.ID).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Errorf("remaining split original rows = %d, want 0", remaining)
		}
		var secondExists bool
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1)`, secondID).Scan(&secondExists); err != nil || !secondExists {
			t.Errorf("second split part exists = %v, err = %v; want true", secondExists, err)
		}
	})
}

func TestActivityDeletePhotosEditsAndOtherAccount(t *testing.T) {
	f := newOriginalDeleteFixture(t, "local")
	ctx := t.Context()

	otherUser := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		otherUser, "other-"+otherUser, otherUser+"@example.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, otherUser)
	})

	sharedPayload := []byte("synthetic-same-hash-across-accounts-" + uuid.NewString())
	deletedAct := f.insertActivity(t, f.user, "", "cycling", "")
	survivingAct := f.insertActivity(t, f.user, "", "cycling", "")
	otherAct := f.insertActivity(t, otherUser, "", "cycling", "")

	delOrig1 := f.importOriginalVersion(t, f.user, deletedAct, "", "v1.fit", sharedPayload)
	delOrig2 := f.importOriginalVersion(t, f.user, deletedAct, delOrig1.ID, "v2.fit", []byte("synthetic-v2-"+uuid.NewString()))
	survOrig := f.importOriginalVersion(t, f.user, survivingAct, "", "surv.fit", []byte("synthetic-surv-"+uuid.NewString()))
	otherOrig := f.importOriginalVersion(t, otherUser, otherAct, "", "other.fit", sharedPayload)

	attachAssets := func(userID, actID string) []string {
		photoID := uuid.NewString()
		if _, err := f.pool.Exec(ctx, `
			INSERT INTO activity_photos (id, user_id, activity_id, original_filename, content_type, file_size_bytes)
			VALUES ($1, $2, $3, 'photo.jpg', 'image/jpeg', 9)`, photoID, userID, actID); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, spec := range []struct{ kind, pType, pID string }{
			{"edit", "activity", actID},
			{"media", "activity", actID},
			{"thumb", "photo", photoID},
		} {
			rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID: userID, FileType: spec.kind, FileName: uuid.NewString() + ".bin",
				ContentType: "application/octet-stream", SizeBytes: 9,
				ParentType: &spec.pType, ParentID: &spec.pID,
				Tags: map[string]string{"year": "2026", "month": "06", "day": "15", "time": uuid.NewString()[:8], "sport": "cycling", "title": "Synthetic"},
			}, bytes.NewBufferString("synthetic"))
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, rec.ID)
			if spec.kind == "media" {
				if _, err := f.pool.Exec(ctx, `UPDATE activity_photos SET file_id = $1 WHERE id = $2`, rec.ID, photoID); err != nil {
					t.Fatal(err)
				}
			}
		}
		return ids
	}

	delAssets := append([]string{delOrig1.ID, delOrig2.ID}, attachAssets(f.user, deletedAct)...)
	survAssets := append([]string{survOrig.ID}, attachAssets(f.user, survivingAct)...)

	rr := f.deleteSingle(t, f.user, deletedAct, "")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", rr.Code, rr.Body.String())
	}

	var deletedRemaining, survivingRemaining, otherRemaining int
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = ANY($1::uuid[])`, delAssets).Scan(&deletedRemaining); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = ANY($1::uuid[])`, survAssets).Scan(&survivingRemaining); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = $1 AND user_id = $2`, otherOrig.ID, otherUser).Scan(&otherRemaining); err != nil {
		t.Fatal(err)
	}

	if deletedRemaining != 0 {
		t.Errorf("deleted activity remaining files = %d, want 0", deletedRemaining)
	}
	if survivingRemaining != len(survAssets) {
		t.Errorf("surviving activity remaining files = %d, want %d", survivingRemaining, len(survAssets))
	}
	if otherRemaining != 1 {
		t.Errorf("other account file count = %d, want 1", otherRemaining)
	}
}
