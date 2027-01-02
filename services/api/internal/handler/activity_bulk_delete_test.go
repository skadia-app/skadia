package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type bulkDeleteFixture struct {
	pool *pgxpool.Pool
	h    *Handler
	user string
	dir  string
}

func newBulkDeleteFixture(t *testing.T) bulkDeleteFixture {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	user := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, user, "bulk-"+user, user+"@example.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user)
	})
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
	return bulkDeleteFixture{pool, &Handler{DB: &database.DB{Pool: pool}, ShadowFS: fs}, user, dir}
}

func (f bulkDeleteFixture) activity(t *testing.T, parent string) (string, string) {
	t.Helper()
	id := uuid.NewString()
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO activities
		(id, user_id, sport_type, started_at, parent_id) VALUES ($1, $2, 'cycling', NOW(), NULLIF($3, '')::uuid)`, id, f.user, parent); err != nil {
		t.Fatal(err)
	}
	parentType := "activity"
	rec, err := f.h.ShadowFS.Put(context.Background(), shadowfs.FileEntry{
		UserID: f.user, FileType: "activity", FileName: id + ".fit", ContentType: "application/octet-stream",
		SizeBytes: 9, ParentType: &parentType, ParentID: &id,
		Tags: map[string]string{"year": "2026", "month": "01", "day": "01", "time": id, "sport": "cycling"},
	}, bytes.NewBufferString("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `UPDATE activities SET file_id = $1 WHERE id = $2`, rec.ID, id); err != nil {
		t.Fatal(err)
	}
	return id, rec.ID
}

func (f bulkDeleteFixture) request(t *testing.T, ctx context.Context, ids ...string) *httptest.ResponseRecorder {
	t.Helper()
	return f.requestSources(t, ctx, "", ids...)
}

func (f bulkDeleteFixture) requestSources(t *testing.T, ctx context.Context, sources string, ids ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ids": ids, "sources": sources})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities", bytes.NewReader(body))
	req = req.WithContext(context.WithValue(ctx, middleware.UserIDKey, f.user))
	rr := httptest.NewRecorder()
	f.h.DeleteActivities(rr, req)
	return rr
}

type bulkDeleteOrderFS struct {
	shadowfs.ShadowFS
	beforeDelete func(context.Context, string)
}

func (fs bulkDeleteOrderFS) Delete(ctx context.Context, userID, fileID string) error {
	fs.beforeDelete(ctx, fileID)
	return fs.ShadowFS.Delete(ctx, userID, fileID)
}

func TestDeleteActivityParentOnlyRefreshesRetainedLegGear(t *testing.T) {
	f := newBulkDeleteFixture(t)
	ctx := t.Context()
	parentID, primaryID, legID, otherLegID, gearID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, parent_id, distance_m)
		VALUES ($1, $2, 'multisport', now(), NULL, 30000), ($3, $2, 'cycling', now(), NULL, 30000),
		       ($4, $2, 'cycling', now(), $1, 25000), ($5, $2, 'running', now(), $1, 5000)`,
		parentID, f.user, primaryID, legID, otherLegID); err != nil {
		t.Fatalf("insert recording group activities: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Leg bike', 'bike', 'bike')`, gearID, f.user); err != nil {
		t.Fatalf("insert leg gear: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'user')`, f.user, legID, gearID); err != nil {
		t.Fatalf("assign gear only to leg: %v", err)
	}
	if _, err := f.h.DB.CreateRecordingGroup(ctx, f.user, []string{primaryID, parentID}, primaryID, ""); err != nil {
		t.Fatalf("create recording group: %v", err)
	}
	var secondary bool
	if err := f.pool.QueryRow(ctx, `SELECT is_group_secondary FROM activities WHERE id = $1 AND user_id = $2`,
		parentID, f.user).Scan(&secondary); err != nil || !secondary {
		t.Fatalf("multisport parent is secondary = %t, err = %v", secondary, err)
	}
	if err := f.h.DB.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatalf("seed leg gear totals: %v", err)
	}
	assertUsage := func(wantCount int, wantDistance float64) {
		t.Helper()
		var count int
		var distance float64
		if err := f.pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1 AND user_id = $2`,
			gearID, f.user).Scan(&count, &distance); err != nil {
			t.Fatalf("read leg gear totals: %v", err)
		}
		if count != wantCount || distance != wantDistance {
			t.Fatalf("retained leg gear usage = (%d, %.0f), want (%d, %.0f)", count, distance, wantCount, wantDistance)
		}
	}
	assertUsage(0, 0)

	router := chi.NewRouter()
	router.Delete("/api/v1/activities/{id}", f.h.DeleteActivity)
	req := httptest.NewRequestWithContext(context.WithValue(ctx, middleware.UserIDKey, f.user), http.MethodDelete, "/api/v1/activities/"+parentID, nil)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete parent only: status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var parentExists bool
	if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1 AND user_id = $2)`,
		parentID, f.user).Scan(&parentExists); err != nil || parentExists {
		t.Fatalf("parent exists after delete = %t, err = %v", parentExists, err)
	}
	var retained int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activities
		WHERE user_id = $1 AND id = ANY($2::uuid[]) AND parent_id IS NULL AND NOT is_group_secondary`,
		f.user, []string{legID, otherLegID}).Scan(&retained); err != nil || retained != 2 {
		t.Fatalf("visible detached legs = %d, err = %v; want 2", retained, err)
	}
	var assignments int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments
		WHERE user_id = $1 AND activity_id = $2 AND gear_id = $3 AND role_key = 'primary' AND source = 'user'`,
		f.user, legID, gearID).Scan(&assignments); err != nil || assignments != 1 {
		t.Fatalf("retained primary gear assignments = %d, err = %v; want 1", assignments, err)
	}
	assertUsage(1, 25000)
}

func TestBulkDeleteCommitsBeforeFileCleanup(t *testing.T) {
	f := newBulkDeleteFixture(t)
	parent, _ := f.activity(t, "")
	child, _ := f.activity(t, parent)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleaned := 0
	f.h.ShadowFS = bulkDeleteOrderFS{f.h.ShadowFS, func(cleanupCtx context.Context, _ string) {
		cleaned++
		var remaining int
		if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM activities WHERE id = ANY($1::uuid[])`, []string{parent, child}).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Errorf("storage cleanup ran with %d active rows", remaining)
		}
		cancel()
		if err := cleanupCtx.Err(); err != nil {
			t.Errorf("cleanup inherited request cancellation: %v", err)
		}
	}}
	rr := f.requestSources(t, ctx, "delete", parent, parent)
	if rr.Code != http.StatusOK || cleaned != 2 {
		t.Fatalf("status=%d cleaned=%d body=%s", rr.Code, cleaned, rr.Body.String())
	}
	var response struct {
		Deleted int `json:"deleted"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil || response.Deleted != 2 {
		t.Fatalf("deleted response=%+v err=%v", response, err)
	}
}

func TestActivityDeleteFileCleanupRenewsExpiredDeadline(t *testing.T) {
	f := newBulkDeleteFixture(t)
	ctx := t.Context()
	activityID, fileID := f.activity(t, "")
	var path string
	if err := f.pool.QueryRow(ctx, `SELECT storage_path FROM user_files WHERE id = $1 AND user_id = $2`,
		fileID, f.user).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if n, err := f.h.DB.DeleteActivities(ctx, f.user, []string{activityID}); err != nil || n != 1 {
		t.Fatalf("commit activity delete: count = %d, err = %v", n, err)
	}

	// Simulate reaching post-commit cleanup after the delete deadline expired,
	// without slowing the transaction or waiting for the real timeout.
	expired, cancel := context.WithTimeout(ctx, 0)
	defer cancel()
	var cleaned bool
	f.h.ShadowFS = bulkDeleteOrderFS{f.h.ShadowFS, func(cleanupCtx context.Context, id string) {
		cleaned = id == fileID
		if err := cleanupCtx.Err(); err != nil {
			t.Errorf("cleanup inherited the expired transaction context: %v", err)
		}
		deadline, ok := cleanupCtx.Deadline()
		if remaining := time.Until(deadline); !ok || remaining <= 0 || remaining > time.Minute {
			t.Errorf("cleanup must have a live, bounded deadline, remaining = %v", remaining)
		}
	}}
	if pending := f.h.cleanupBulkActivityFiles(expired, f.user, activityFiles{ids: []string{fileID}}); pending || !cleaned {
		t.Fatalf("cleanup with expired delete context: pending = %t, file reached storage = %t", pending, cleaned)
	}
	var registered bool
	if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1 AND user_id = $2)`,
		fileID, f.user).Scan(&registered); err != nil || registered {
		t.Errorf("deleted file remains registered = %t, err = %v", registered, err)
	}
	if exists, err := shadowfs.NewLocalBackend(f.dir).Exists(ctx, path, nil); err != nil || exists {
		t.Errorf("physical file remains = %t, err = %v", exists, err)
	}
}

func TestBulkDeletePreservesRowsWhenChildLockTimesOut(t *testing.T) {
	f := newBulkDeleteFixture(t)
	parent, fileID := f.activity(t, "")
	child, _ := f.activity(t, parent)
	unlock, err := f.h.DB.AcquireActivityPostProcessLock(context.Background(), child)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rr := f.requestSources(t, ctx, "delete", parent)
	assertRecordingConflict(t, rr, fusionCodeBusy)
	var count int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM activities WHERE id = ANY($1::uuid[])`, []string{parent, child}).Scan(&count); err != nil || count != 2 {
		t.Fatalf("remaining=%d err=%v, want 2", count, err)
	}
	file, err := f.h.ShadowFS.Get(context.Background(), f.user, fileID)
	if err != nil {
		t.Fatalf("original no longer readable: %v", err)
	}
	_ = file.Close()
}

func TestBulkDeletePreservesSharedOriginal(t *testing.T) {
	f := newBulkDeleteFixture(t)
	deleted, sharedFile := f.activity(t, "")
	survivor, _ := f.activity(t, "")
	if _, err := f.pool.Exec(context.Background(), `UPDATE activities SET file_id = $1 WHERE id = $2`, sharedFile, survivor); err != nil {
		t.Fatal(err)
	}
	rr := f.request(t, context.Background(), deleted)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var fileID string
	if err := f.pool.QueryRow(context.Background(), `SELECT COALESCE(file_id::text, '') FROM activities WHERE id = $1`, survivor).Scan(&fileID); err != nil || fileID != sharedFile {
		t.Fatalf("surviving file=%q err=%v, want %q", fileID, err, sharedFile)
	}
	file, err := f.h.ShadowFS.Get(context.Background(), f.user, sharedFile)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
}

func (f bulkDeleteFixture) attachment(t *testing.T, fileID, entityType, entityID string) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO file_attachments
		(file_id, user_id, entity_type, entity_id) VALUES ($1, $2, $3, $4) RETURNING id::text`,
		fileID, f.user, entityType, entityID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestBulkDeleteRemovesDeletedAttachments(t *testing.T) {
	for _, tc := range []struct {
		name, entityType string
		shared           bool
	}{
		{"activity", "activities", false},
		{"photo", "activity_photos", false},
		{"shared activity", "activities", true},
		{"shared photo", "activity_photos", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBulkDeleteFixture(t)
			ctx := context.Background()
			deleted, fileID := f.activity(t, "")
			entityID := func(activityID string) string {
				if tc.entityType == "activities" {
					return activityID
				}
				id := uuid.NewString()
				if _, err := f.pool.Exec(ctx, `INSERT INTO activity_photos
					(id, user_id, activity_id, original_filename, content_type, file_size_bytes)
					VALUES ($1, $2, $3, 'synthetic.jpg', 'image/jpeg', 9)`, id, f.user, activityID); err != nil {
					t.Fatal(err)
				}
				return id
			}
			deadAttachment := f.attachment(t, fileID, tc.entityType, entityID(deleted))
			var liveAttachment string
			if tc.shared {
				survivor, _ := f.activity(t, "")
				// Only the bookmark, not a direct file_id, protects this file.
				liveAttachment = f.attachment(t, fileID, tc.entityType, entityID(survivor))
			}
			var path string
			if err := f.pool.QueryRow(ctx, `SELECT storage_path FROM user_files WHERE id = $1`, fileID).Scan(&path); err != nil {
				t.Fatal(err)
			}
			rr := f.request(t, ctx, deleted)
			if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `{"deleted":1}` {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var exists bool
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM file_attachments WHERE id = $1)`, deadAttachment).Scan(&exists); err != nil || exists {
				t.Errorf("deleted entity's attachment remains=%v err=%v", exists, err)
			}
			if tc.shared {
				if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM file_attachments WHERE id = $1)`, liveAttachment).Scan(&exists); err != nil || !exists {
					t.Errorf("surviving attachment remains=%v err=%v", exists, err)
				}
				file, err := f.h.ShadowFS.Get(ctx, f.user, fileID)
				if err != nil {
					t.Fatalf("surviving attachment's file is unreadable: %v", err)
				}
				_ = file.Close()
			}
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, fileID).Scan(&exists); err != nil || exists != tc.shared {
				t.Errorf("file registration remains=%v err=%v, want %v", exists, err, tc.shared)
			}
			if exists, err := shadowfs.NewLocalBackend(f.dir).Exists(ctx, path, nil); err != nil || exists != tc.shared {
				t.Errorf("physical file remains=%v err=%v, want %v", exists, err, tc.shared)
			}
		})
	}
}

func TestBulkDeleteCleansSharedOriginalAfterLastActivity(t *testing.T) {
	for _, column := range []string{"file_id", "sidecar_file_id", "photo"} {
		t.Run(column, func(t *testing.T) {
			f := newBulkDeleteFixture(t)
			first, shared := f.activity(t, "")
			last, _ := f.activity(t, "")
			ctx := context.Background()
			if column == "photo" {
				for _, activityID := range []string{first, last} {
					photoID := uuid.NewString()
					if _, err := f.pool.Exec(ctx, `INSERT INTO activity_photos
						(id, user_id, activity_id, file_id, original_filename, content_type, file_size_bytes)
						VALUES ($1, $2, $3, $4, 'synthetic.jpg', 'image/jpeg', 9)`, photoID, f.user, activityID, shared); err != nil {
						t.Fatal(err)
					}
					if activityID == first {
						if _, err := f.pool.Exec(ctx, `UPDATE user_files SET parent_type = 'photo', parent_id = $1 WHERE id = $2`, photoID, shared); err != nil {
							t.Fatal(err)
						}
					}
				}
			} else if _, err := f.pool.Exec(ctx, `UPDATE activities SET `+column+` = $1 WHERE id = $2`, shared, last); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{first, last} {
				rr := f.request(t, ctx, id)
				if rr.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
				}
				var exists bool
				if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, shared).Scan(&exists); err != nil {
					t.Fatal(err)
				}
				if exists != (id == first) {
					t.Fatalf("shared file remains=%v after deleting %s", exists, id)
				}
			}
		})
	}
}

func TestBulkDeleteCleansReplacementChain(t *testing.T) {
	for _, parentType := range []string{"activity", "photo"} {
		t.Run(parentType, func(t *testing.T) {
			f := newBulkDeleteFixture(t)
			id, _ := f.activity(t, "")
			parentID := id
			ctx := context.Background()
			if parentType == "photo" {
				parentID = uuid.NewString()
				if _, err := f.pool.Exec(ctx, `INSERT INTO activity_photos
					(id, user_id, activity_id, original_filename, content_type, file_size_bytes)
					VALUES ($1, $2, $3, 'synthetic.jpg', 'image/jpeg', 9)`, parentID, f.user, id); err != nil {
					t.Fatal(err)
				}
			}
			fileType := "activity"
			if parentType == "photo" {
				fileType = "media"
			}
			var fileIDs []string
			for range 3 {
				rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
					UserID: f.user, FileType: fileType, FileName: uuid.NewString() + ".bin", ContentType: "application/octet-stream",
					SizeBytes: 9, ParentType: &parentType, ParentID: &parentID,
					Tags: map[string]string{"year": "2026", "month": "01", "day": "01", "time": uuid.NewString(), "sport": "cycling", "title": uuid.NewString()},
				}, bytes.NewBufferString("synthetic"))
				if err != nil {
					t.Fatal(err)
				}
				if len(fileIDs) > 0 {
					if _, err := f.pool.Exec(ctx, `UPDATE user_files SET status = 'archived', replaced_by = $1 WHERE id = $2`, rec.ID, fileIDs[len(fileIDs)-1]); err != nil {
						t.Fatal(err)
					}
				}
				fileIDs = append(fileIDs, rec.ID)
			}
			rr := f.request(t, ctx, id)
			if rr.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var remaining int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM user_files WHERE id = ANY($1::uuid[])`, fileIDs).Scan(&remaining); err != nil || remaining != 0 {
				t.Fatalf("remaining replacement files=%d err=%v, want 0", remaining, err)
			}
		})
	}
}

func TestBulkDeletePreservesFileWithLiveMetadataParent(t *testing.T) {
	f := newBulkDeleteFixture(t)
	deleted, fileID := f.activity(t, "")
	live, _ := f.activity(t, "")
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `UPDATE user_files SET parent_id = $1 WHERE id = $2`, live, fileID); err != nil {
		t.Fatal(err)
	}
	rr := f.request(t, ctx, deleted)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	file, err := f.h.ShadowFS.Get(ctx, f.user, fileID)
	if err != nil {
		t.Fatalf("live parent's original no longer readable: %v", err)
	}
	_ = file.Close()
}

func TestBulkDeleteExceedsPoolSize(t *testing.T) {
	f := newBulkDeleteFixture(t)
	var ids []string
	for range 4 {
		id, _ := f.activity(t, "")
		ids = append(ids, id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rr := f.request(t, ctx, ids...)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestBulkDeleteDatabaseFailurePreservesFilesAndQueue(t *testing.T) {
	for _, blockedTable := range []string{"activities", "file_attachments"} {
		t.Run(blockedTable, func(t *testing.T) {
			f := newBulkDeleteFixture(t)
			id, fileID := f.activity(t, "")
			attachmentID := f.attachment(t, fileID, "activities", id)
			guardID := id
			if blockedTable == "file_attachments" {
				guardID = attachmentID
			}
			ctx := context.Background()
			// A disposable fixture prevents this synthetic row from being deleted,
			// without changing application tables, triggers, or permissions.
			schema := pgx.Identifier{"bulk_delete_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
			if _, err := f.pool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := f.pool.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
					t.Errorf("drop synthetic guard schema: %v", err)
				}
			}()
			if _, err := f.pool.Exec(ctx, `CREATE TABLE `+schema+`.guard (entity_id uuid REFERENCES public.`+blockedTable+`(id))`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(ctx, `INSERT INTO `+schema+`.guard VALUES ($1)`, guardID); err != nil {
				t.Fatal(err)
			}
			var queueID string
			if err := f.pool.QueryRow(ctx, `INSERT INTO import_queue
				(user_id, queue_type, original_filename, content_type, metadata)
				VALUES ($1, 'sport_conflict', 'synthetic.fit', 'application/octet-stream', jsonb_build_object('activity_id', $2::text)) RETURNING id::text`, f.user, id).Scan(&queueID); err != nil {
				t.Fatal(err)
			}
			rr := f.request(t, ctx, id)
			if rr.Code != http.StatusInternalServerError {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var status, remainingFile string
			if err := f.pool.QueryRow(ctx, `SELECT status FROM import_queue WHERE id = $1`, queueID).Scan(&status); err != nil || status != "pending" {
				t.Errorf("queue status=%q err=%v, want pending", status, err)
			}
			if err := f.pool.QueryRow(ctx, `SELECT COALESCE(file_id::text, '') FROM activities WHERE id = $1`, id).Scan(&remainingFile); err != nil || remainingFile != fileID {
				t.Errorf("remaining file=%q err=%v, want %q", remainingFile, err, fileID)
			}
			var exists bool
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM file_attachments WHERE id = $1)`, attachmentID).Scan(&exists); err != nil || !exists {
				t.Errorf("attachment remains=%v err=%v, want true", exists, err)
			}
			file, err := f.h.ShadowFS.Get(ctx, f.user, fileID)
			if err != nil {
				t.Fatalf("original no longer readable: %v", err)
			}
			_ = file.Close()
		})
	}
}

func TestBulkDeleteChangedSelectionLeavesActivitiesIntact(t *testing.T) {
	f := newBulkDeleteFixture(t)
	parent, _ := f.activity(t, "")
	child, _ := f.activity(t, parent)
	ctx := context.Background()
	plan, err := f.h.DB.PlanActivityDeletion(ctx, f.user, []string{parent}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET parent_id = NULL WHERE id = $1`, child); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.DB.DeletePlannedActivities(ctx, f.user, plan); !errors.Is(err, database.ErrActivityDeleteSelectionChanged) {
		t.Fatalf("changed selection error=%v", err)
	}
	var count int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE id = ANY($1::uuid[])`, []string{parent, child}).Scan(&count); err != nil || count != 2 {
		t.Fatalf("remaining=%d err=%v, want 2", count, err)
	}
}

type bulkDeleteFailFS struct{ shadowfs.ShadowFS }

func (bulkDeleteFailFS) Delete(context.Context, string, string) error {
	return errors.New("synthetic storage unavailable")
}

func TestBulkDeleteReportsPostCommitCleanupFailure(t *testing.T) {
	f := newBulkDeleteFixture(t)
	id, fileID := f.activity(t, "")
	f.h.ShadowFS = bulkDeleteFailFS{f.h.ShadowFS}
	rr := f.request(t, context.Background(), id)
	var response struct {
		Deleted        int  `json:"deleted"`
		CleanupPending bool `json:"cleanup_pending"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || response.Deleted != 1 || !response.CleanupPending {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var exists bool
	if err := f.pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM activities WHERE id=$1)`, id).Scan(&exists); err != nil || exists {
		t.Fatalf("activity remains=%v err=%v", exists, err)
	}
	file, err := f.h.ShadowFS.Get(context.Background(), f.user, fileID)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
}

func TestBulkDeleteCleansEditsAndPhotoDerivatives(t *testing.T) {
	f := newBulkDeleteFixture(t)
	id, original := f.activity(t, "")
	ctx := context.Background()
	photoID := uuid.NewString()
	if _, err := f.pool.Exec(ctx, `INSERT INTO activity_photos
		(id, user_id, activity_id, original_filename, content_type, file_size_bytes)
		VALUES ($1, $2, $3, 'synthetic.jpg', 'image/jpeg', 9)`, photoID, f.user, id); err != nil {
		t.Fatal(err)
	}
	fileIDs := []string{original}
	for _, entry := range []struct{ kind, parentType, parentID string }{
		{"edit", "activity", id}, {"media", "photo", photoID}, {"thumb", "photo", photoID},
	} {
		rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID: f.user, FileType: entry.kind, FileName: uuid.NewString() + ".bin", ContentType: "application/octet-stream",
			SizeBytes: 9, ParentType: &entry.parentType, ParentID: &entry.parentID,
			Tags: map[string]string{"year": "2026", "month": "01", "day": "01", "time": uuid.NewString(), "sport": "cycling", "title": "Synthetic"},
		}, bytes.NewBufferString("synthetic"))
		if err != nil {
			t.Fatal(err)
		}
		fileIDs = append(fileIDs, rec.ID)
		if entry.kind == "media" {
			if _, err := f.pool.Exec(ctx, `UPDATE activity_photos SET file_id = $1 WHERE id = $2`, rec.ID, photoID); err != nil {
				t.Fatal(err)
			}
		}
	}
	rr := f.request(t, ctx, id)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var remaining int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM user_files WHERE id = ANY($1::uuid[])`, fileIDs).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining assets=%d err=%v", remaining, err)
	}
}

// Inject failures below UnifiedShadowFS, where physical cleanup can fail after
// its registry deletion has already succeeded.
type bulkDeleteStorageBackend struct {
	shadowfs.StorageBackend
	failPrimary, failCompanion bool
	attempts                   []string
}

func (b *bulkDeleteStorageBackend) Delete(ctx context.Context, path string, opts *shadowfs.BackendOpts) error {
	b.attempts = append(b.attempts, path)
	companion := strings.HasSuffix(path, ".meta")
	if (companion && b.failCompanion) || (!companion && b.failPrimary) {
		return errors.New("synthetic physical cleanup failure")
	}
	return b.StorageBackend.Delete(ctx, path, opts)
}

func TestBulkDeleteReportsUnifiedCleanupOutcome(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		primary, companion, unavailable, missing bool
	}{
		{name: "complete"},
		{name: "primary failure", primary: true},
		{name: "companion failure", companion: true},
		{name: "both failures", primary: true, companion: true},
		{name: "backend unavailable", unavailable: true},
		{name: "already missing", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBulkDeleteFixture(t)
			ctx := context.Background()
			id, fileID := f.activity(t, "")
			if err := f.h.ShadowFS.PutCompanion(ctx, f.user, fileID, ".meta", []byte("{}")); err != nil {
				t.Fatal(err)
			}
			var path string
			if err := f.pool.QueryRow(ctx, `SELECT storage_path FROM user_files WHERE id = $1`, fileID).Scan(&path); err != nil {
				t.Fatal(err)
			}
			local := shadowfs.NewLocalBackend(f.dir)
			if tc.missing {
				for _, name := range []string{path, path + ".meta"} {
					if err := local.Delete(ctx, name, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			backend := &bulkDeleteStorageBackend{StorageBackend: local, failPrimary: tc.primary, failCompanion: tc.companion}
			f.h.ShadowFS = shadowfs.NewUnifiedShadowFS(f.pool, backend, nil, "local", f.dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
			if tc.unavailable {
				if _, err := f.pool.Exec(ctx, `UPDATE user_files SET storage_backend = 's3' WHERE id = $1`, fileID); err != nil {
					t.Fatal(err)
				}
			}
			rr := f.request(t, ctx, id)
			wantPending := tc.primary || tc.companion || tc.unavailable
			var response struct {
				Deleted        int  `json:"deleted"`
				CleanupPending bool `json:"cleanup_pending"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if rr.Code != http.StatusOK || response.Deleted != 1 || response.CleanupPending != wantPending {
				t.Errorf("status=%d body=%s, want deleted=1 cleanup_pending=%v", rr.Code, rr.Body.String(), wantPending)
			}
			if strings.Contains(rr.Body.String(), "synthetic") || strings.Contains(rr.Body.String(), path) {
				t.Error("response exposed storage failure details")
			}
			var remaining int
			if err := f.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM activities WHERE id = $1) + (SELECT count(*) FROM user_files WHERE id = $2)`, id, fileID).Scan(&remaining); err != nil || remaining != 0 {
				t.Fatalf("remaining records=%d err=%v", remaining, err)
			}
			for _, check := range []struct {
				path    string
				remains bool
			}{
				{path, tc.primary || tc.unavailable}, {path + ".meta", tc.companion || tc.unavailable},
			} {
				if exists, err := local.Exists(ctx, check.path, nil); err != nil || exists != check.remains {
					t.Errorf("physical file %s exists=%v err=%v, want %v", check.path, exists, err, check.remains)
				}
			}
			wantAttempts := 2
			if tc.unavailable {
				wantAttempts = 0
			}
			if len(backend.attempts) != wantAttempts {
				t.Errorf("delete attempts=%v, want %d", backend.attempts, wantAttempts)
			}
			rr = f.request(t, ctx, id)
			if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `{"deleted":0}` || len(backend.attempts) != wantAttempts {
				t.Errorf("repeat deletion status=%d body=%s attempts=%v", rr.Code, rr.Body.String(), backend.attempts)
			}
		})
	}
}
