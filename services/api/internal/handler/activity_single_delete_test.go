package handler

import (
	"bytes"
	"context"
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
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

type singleDeleteFixture struct {
	pool *pgxpool.Pool
	h    *Handler
	user string
}

func newSingleDeleteFixture(t *testing.T, maxConns int32) singleDeleteFixture {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	user := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1, $2, $3, true, 'test')`, user, "single-"+user, user+"@example.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, user) })
	dir := t.TempDir()
	fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	return singleDeleteFixture{pool, &Handler{DB: &database.DB{Pool: pool}, ShadowFS: fs}, user}
}

func (f singleDeleteFixture) activity(t *testing.T, parent string) (string, string) {
	t.Helper()
	return f.activityWithID(t, parent, uuid.NewString())
}

func (f singleDeleteFixture) activityWithID(t *testing.T, parent, id string) (string, string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `INSERT INTO activities (id,user_id,sport_type,started_at,parent_id) VALUES ($1,$2,'cycling',NOW(),NULLIF($3,'')::uuid)`, id, f.user, parent); err != nil {
		t.Fatal(err)
	}
	parentType := "activity"
	rec, err := f.h.ShadowFS.Put(ctx, shadowfs.FileEntry{UserID: f.user, FileType: "activity", FileName: id + ".fit", ContentType: "application/octet-stream", SizeBytes: 9, ParentType: &parentType, ParentID: &id, Tags: map[string]string{"year": "2026", "month": "01", "day": "01", "time": id, "sport": "cycling"}}, bytes.NewBufferString("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id=$1 WHERE id=$2`, rec.ID, id); err != nil {
		t.Fatal(err)
	}
	return id, rec.ID
}

func (f singleDeleteFixture) request(t *testing.T, ctx context.Context, id, mode string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+id+"?sources="+mode, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", id)
	req = req.WithContext(context.WithValue(context.WithValue(ctx, chi.RouteCtxKey, route), middleware.UserIDKey, f.user))
	rr := httptest.NewRecorder()
	f.h.DeleteActivity(rr, req)
	return rr
}

func TestSingleDeleteAcceptsCanonicalAndUppercaseIDs(t *testing.T) {
	const canonicalID = "abcdef01-1234-4111-8111-1234567890ab"
	for _, requestID := range []string{canonicalID, strings.ToUpper(canonicalID)} {
		t.Run(requestID, func(t *testing.T) {
			f := newSingleDeleteFixture(t, 8)
			id, fileID := f.activityWithID(t, "", canonicalID)
			other := newSingleDeleteFixture(t, 8)
			survivor, _ := other.activity(t, "")
			ctx := t.Context()

			// The alternate spelling must not change the ownership check.
			rr := other.request(t, ctx, requestID, "")
			if rr.Code != http.StatusNotFound {
				t.Fatalf("non-owner status=%d body=%s", rr.Code, rr.Body.String())
			}
			var exists bool
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id=$1 AND user_id=$2)`, id, f.user).Scan(&exists); err != nil || !exists {
				t.Fatalf("activity remains after rejected deletion=%v err=%v", exists, err)
			}
			file, err := f.h.ShadowFS.Get(ctx, f.user, fileID)
			if err != nil {
				t.Fatal(err)
			}
			_ = file.Close()

			rr = f.request(t, ctx, requestID, "")
			if rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
				t.Fatalf("owner status=%d body=%s", rr.Code, rr.Body.String())
			}
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id=$1)`, id).Scan(&exists); err != nil || exists {
				t.Errorf("deleted activity remains=%v err=%v", exists, err)
			}
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_files WHERE id=$1)`, fileID).Scan(&exists); err != nil || exists {
				t.Errorf("deleted activity file remains=%v err=%v", exists, err)
			}
			if err := f.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id=$1 AND user_id=$2)`, survivor, other.user).Scan(&exists); err != nil || !exists {
				t.Errorf("unrelated activity remains=%v err=%v", exists, err)
			}
		})
	}
}

func TestSingleDeleteFailurePreservesRowsFilesAndQueue(t *testing.T) {
	for _, tc := range []struct{ mode, blocked string }{{"", "parent"}, {"keep", "parent"}, {"restore", "parent"}, {"delete", "parent"}, {"delete", "child"}} {
		t.Run(tc.mode+"/"+tc.blocked, func(t *testing.T) {
			f := newSingleDeleteFixture(t, 8)
			parent, parentFile := f.activity(t, "")
			child, childFile := f.activity(t, parent)
			ctx := context.Background()
			schema := pgx.Identifier{"single_delete_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
			if _, err := f.pool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := f.pool.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
					t.Errorf("drop synthetic guard: %v", err)
				}
			}()
			blocked := parent
			if tc.blocked == "child" {
				blocked = child
			}
			if _, err := f.pool.Exec(ctx, `CREATE TABLE `+schema+`.guard (activity_id uuid REFERENCES public.activities(id))`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(ctx, `INSERT INTO `+schema+`.guard VALUES ($1)`, blocked); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{parent, child} {
				if _, err := f.pool.Exec(ctx, `INSERT INTO import_queue(user_id,queue_type,original_filename,content_type,metadata) VALUES ($1,'sport_conflict','synthetic.fit','application/octet-stream',jsonb_build_object('activity_id',$2::text))`, f.user, id); err != nil {
					t.Fatal(err)
				}
			}
			rr := f.request(t, ctx, parent, tc.mode)
			if rr.Code != http.StatusInternalServerError {
				t.Errorf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var remaining int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE id=ANY($1::uuid[])`, []string{parent, child}).Scan(&remaining); err != nil || remaining != 2 {
				t.Errorf("remaining rows=%d err=%v", remaining, err)
			}
			var actualParent string
			if err := f.pool.QueryRow(ctx, `SELECT COALESCE(parent_id::text,'') FROM activities WHERE id=$1`, child).Scan(&actualParent); err != nil || actualParent != parent {
				t.Errorf("child parent=%q err=%v, want %q", actualParent, err, parent)
			}
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM import_queue WHERE user_id=$1 AND status='pending'`, f.user).Scan(&remaining); err != nil || remaining != 2 {
				t.Errorf("pending queue=%d err=%v", remaining, err)
			}
			for _, fileID := range []string{parentFile, childFile} {
				file, err := f.h.ShadowFS.Get(ctx, f.user, fileID)
				if err != nil {
					t.Errorf("original unreadable: %v", err)
				} else {
					_ = file.Close()
				}
			}
		})
	}
}

func TestSingleDeleteSourceModes(t *testing.T) {
	for _, mode := range []string{"", "keep", "restore", "delete"} {
		t.Run(mode, func(t *testing.T) {
			f := newSingleDeleteFixture(t, 2)
			parent, parentFile := f.activity(t, "")
			child, childFile := f.activity(t, parent)
			// More children than the pool has slots must not starve deletion.
			for range 2 {
				f.activity(t, parent)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			rr := f.request(t, ctx, parent, mode)
			if rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			var remaining int
			if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM activities WHERE user_id=$1`, f.user).Scan(&remaining); err != nil {
				t.Fatal(err)
			}
			want := 3
			if mode == "delete" {
				want = 0
			}
			if remaining != want {
				t.Errorf("remaining rows=%d, want %d", remaining, want)
			}
			var fileExists bool
			if err := f.pool.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM user_files WHERE id=$1)`, parentFile).Scan(&fileExists); err != nil || fileExists {
				t.Errorf("deleted parent file remains=%v err=%v", fileExists, err)
			}
			if mode != "delete" {
				var actualParent string
				if err := f.pool.QueryRow(context.Background(), `SELECT COALESCE(parent_id::text,'') FROM activities WHERE id=$1`, child).Scan(&actualParent); err != nil || actualParent != "" {
					t.Errorf("restored parent=%q err=%v", actualParent, err)
				}
				file, err := f.h.ShadowFS.Get(context.Background(), f.user, childFile)
				if err != nil {
					t.Fatal(err)
				}
				_ = file.Close()
			}
		})
	}
}

func TestSingleDeletePreservesSharedOriginal(t *testing.T) {
	f := newSingleDeleteFixture(t, 8)
	deleted, shared := f.activity(t, "")
	survivor, _ := f.activity(t, "")
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id=$1 WHERE id=$2`, shared, survivor); err != nil {
		t.Fatal(err)
	}
	rr := f.request(t, ctx, deleted, "")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var fileID string
	if err := f.pool.QueryRow(ctx, `SELECT COALESCE(file_id::text,'') FROM activities WHERE id=$1`, survivor).Scan(&fileID); err != nil || fileID != shared {
		t.Errorf("surviving file=%q err=%v", fileID, err)
	}
	file, err := f.h.ShadowFS.Get(ctx, f.user, shared)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
}

type singleDeleteOrderFS struct {
	shadowfs.ShadowFS
	beforeDelete func(context.Context)
}

func (fs singleDeleteOrderFS) Delete(ctx context.Context, userID, fileID string) error {
	fs.beforeDelete(ctx)
	return fs.ShadowFS.Delete(ctx, userID, fileID)
}

func TestSingleDeleteCommitsBeforeFileCleanup(t *testing.T) {
	f := newSingleDeleteFixture(t, 8)
	id, _ := f.activity(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleaned := 0
	f.h.ShadowFS = singleDeleteOrderFS{f.h.ShadowFS, func(cleanupCtx context.Context) {
		cleaned++
		var exists bool
		if err := f.pool.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM activities WHERE id=$1)`, id).Scan(&exists); err != nil || exists {
			t.Errorf("cleanup before row commit exists=%v err=%v", exists, err)
		}
		cancel()
		if err := cleanupCtx.Err(); err != nil {
			t.Errorf("cleanup inherited request cancellation: %v", err)
		}
	}}
	rr := f.request(t, ctx, id, "")
	if rr.Code != http.StatusNoContent || cleaned != 1 {
		t.Fatalf("status=%d cleaned=%d body=%s", rr.Code, cleaned, rr.Body.String())
	}
}

// A registered fusion stage may hold the postprocess lock until cancellation.
// Deletion must preempt that stage rather than wait for its longer work budget.
func TestSingleDeletePreemptsRegisteredFusionWork(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		holdChild  bool
		failDelete bool
	}{{name: "parent", mode: "keep"}, {name: "retained child", mode: "keep", holdChild: true}, {name: "deleted child", mode: "delete", holdChild: true}, {name: "failed delete", mode: "keep", failDelete: true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSingleDeleteFixture(t, 8)
			parent, fileID := f.activity(t, "")
			child, _ := f.activity(t, parent)
			heldID := parent
			if tc.holdChild {
				heldID = child
			}
			if tc.failDelete {
				schema := pgx.Identifier{"single_delete_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
				if _, err := f.pool.Exec(t.Context(), `CREATE SCHEMA `+schema); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DROP SCHEMA `+schema+` CASCADE`) })
				if _, err := f.pool.Exec(t.Context(), `CREATE TABLE `+schema+`.guard (activity_id uuid REFERENCES public.activities(id))`); err != nil {
					t.Fatal(err)
				}
				if _, err := f.pool.Exec(t.Context(), `INSERT INTO `+schema+`.guard VALUES ($1)`, parent); err != nil {
					t.Fatal(err)
				}
			}
			ready, finished := make(chan error, 1), make(chan struct{})
			taskID := "post-commit-fusion-cleanup:" + heldID
			shutdown.Go(taskID, func(ctx context.Context) {
				defer close(finished)
				unlock, err := f.h.DB.AcquireActivityPostProcessLock(ctx, heldID)
				ready <- err
				if err != nil {
					return
				}
				defer unlock()
				<-ctx.Done()
			})
			t.Cleanup(func() {
				shutdown.Cancel(taskID)
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Error("synthetic fusion task did not stop")
				}
			})
			select {
			case err := <-ready:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("synthetic fusion task did not acquire its lock")
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			rr := f.request(t, ctx, parent, tc.mode)
			want := http.StatusNoContent
			if tc.failDelete {
				want = http.StatusInternalServerError
			}
			if rr.Code != want {
				t.Errorf("status=%d body=%s, want %d", rr.Code, rr.Body.String(), want)
			}
			if tc.holdChild && tc.mode == "keep" {
				select {
				case <-finished:
					t.Error("deletion cancelled retained source work")
				default:
				}
				shutdown.Cancel(taskID)
			}
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("deletion did not preempt registered fusion work")
			}
			lockCtx, cancelLock := context.WithTimeout(t.Context(), time.Second)
			defer cancelLock()
			unlock, err := f.h.DB.AcquireActivityPostProcessLock(lockCtx, heldID)
			if err != nil {
				t.Fatalf("postprocess lock was not released: %v", err)
			}
			unlock()
			if tc.failDelete {
				var actualParent string
				if err := f.pool.QueryRow(t.Context(), `SELECT parent_id::text FROM activities WHERE id=$1`, child).Scan(&actualParent); err != nil || actualParent != parent {
					t.Errorf("failed deletion changed source: parent=%q err=%v", actualParent, err)
				}
				file, err := f.h.ShadowFS.Get(t.Context(), f.user, fileID)
				if err != nil {
					t.Fatal(err)
				}
				_ = file.Close()
			}
		})
	}
}
