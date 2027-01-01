package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

type activeJobsTestRow struct {
	ID          string  `json:"id"`
	Status      string  `json:"status"`
	TaskKey     *string `json:"task_key"`
	Cancellable bool    `json:"cancellable"`
}

func listActiveJobsAs(t *testing.T, h *Handler, userID string, admin bool) map[string]activeJobsTestRow {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/jobs/active", nil)
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, middleware.IsAdminKey, admin)
	rec := httptest.NewRecorder()
	h.ListActiveJobs(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Jobs []activeJobsTestRow `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out := map[string]activeJobsTestRow{}
	for _, j := range body.Jobs {
		out[j.ID] = j
	}
	return out
}

// System jobs are listed for admins only; runs of hidden tasks only when
// they failed; rows carry task_key and cancellable, and GoJob marks a
// handler-started job cancellable.
func TestListActiveJobsSystemRowsHiddenTasksAndCancellable(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	prefix := "testjobs" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1 OR job_type LIKE $2`, userID, prefix+"%")
	})

	cat := tasks.NewCatalog()
	hiddenKey := prefix + ".hidden"
	visibleKey := prefix + ".visible"
	noop := func(context.Context, tasks.RunContext) error { return nil }
	cat.Register(tasks.Definition{Key: hiddenKey, Run: noop, MaxRuntime: time.Minute, Hidden: true})
	cat.Register(tasks.Definition{Key: visibleKey, Run: noop, MaxRuntime: time.Minute})
	startTestEngine(t, pool, cat, tasks.Hooks{})

	insertRun := func(taskKey, status string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(context.Background(), `
			INSERT INTO background_jobs (user_id, job_type, status, task_key, finished_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $3 = 'running' THEN NULL ELSE now() END)
			RETURNING id`, database.SystemJobUserID, taskKey, status, taskKey).Scan(&id); err != nil {
			t.Fatalf("insert run: %v", err)
		}
		return id
	}
	hiddenRunning := insertRun(hiddenKey, "running")
	visibleRunning := insertRun(visibleKey, "running")
	// A second hidden row of another job type, failed: shown.
	var hiddenFailed string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, finished_at, error)
		VALUES ($1, $2, 'failed', $3, now(), 'boom') RETURNING id`,
		database.SystemJobUserID, prefix+"_failed", hiddenKey).Scan(&hiddenFailed); err != nil {
		t.Fatalf("insert failed run: %v", err)
	}

	userJob, err := db.InsertBackgroundJob(context.Background(), userID, prefix+"_user", nil, nil, 0)
	if err != nil {
		t.Fatalf("insert user job: %v", err)
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	tasks.GoJob(userJob, func(ctx context.Context) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	})

	h := &Handler{DB: db}
	admin := listActiveJobsAs(t, h, userID, true)
	if _, ok := admin[visibleRunning]; !ok {
		t.Error("admin does not see the running system run")
	}
	if j := admin[visibleRunning]; j.TaskKey == nil || *j.TaskKey != visibleKey {
		t.Errorf("task_key = %v, want %s", j.TaskKey, visibleKey)
	}
	if _, ok := admin[hiddenRunning]; ok {
		t.Error("admin sees a running run of a hidden task")
	}
	if _, ok := admin[hiddenFailed]; !ok {
		t.Error("admin does not see a failed run of a hidden task")
	}
	if j, ok := admin[userJob]; !ok || !j.Cancellable {
		t.Errorf("own GoJob row: present=%v cancellable=%v, want cancellable", ok, j.Cancellable)
	}

	user := listActiveJobsAs(t, h, userID, false)
	for _, id := range []string{visibleRunning, hiddenRunning, hiddenFailed} {
		if _, ok := user[id]; ok {
			t.Errorf("non-admin sees system row %s", id)
		}
	}
	if _, ok := user[userJob]; !ok {
		t.Error("non-admin does not see the own job")
	}
}

func TestNotificationReadsAndJobCountsFollowAccount(t *testing.T) {
	pool := testdb.Open(t)
	h := newTestHandler(t, pool)
	a, b := insertTestUser(t, pool), insertTestUser(t, pool)
	day := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	insert := func(userID string, read bool, offset int) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(t.Context(), `INSERT INTO notifications
			(user_id, category, title, read, created_at)
			VALUES ($1, 'import', 'Synthetic import completed', $2, $3) RETURNING id`,
			userID, read, day.Add(time.Duration(offset)*time.Minute)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	insert(a, false, 0)
	insert(a, false, 1)
	newestA := insert(a, true, 2)
	newestB := insert(b, true, 3)

	for _, tc := range []struct {
		name, userID, newestID string
		unread                 int
	}{
		{name: "account A", userID: a, newestID: newestA, unread: 2},
		{name: "account B resets count to zero", userID: b, newestID: newestB, unread: 0},
		{name: "account A again", userID: a, newestID: newestA, unread: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := func(path string, handler http.HandlerFunc) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, tc.userID))
				rec := httptest.NewRecorder()
				handler(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: status = %d, body = %s", path, rec.Code, rec.Body.String())
				}
				return rec
			}
			var list struct {
				Items []struct {
					ID     string `json:"id"`
					UserID string `json:"user_id"`
					Read   bool   `json:"read"`
				} `json:"items"`
				Unread *int `json:"unread_count"`
			}
			rec := request("/api/v1/notifications?limit=1", h.ListNotifications)
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
				t.Fatal(err)
			}
			if len(list.Items) != 1 {
				t.Fatalf("items = %+v; want one newest notification", list.Items)
			}
			if got := list.Items[0]; got.ID != tc.newestID || got.UserID != tc.userID || !got.Read {
				t.Errorf("newest notification = %+v; want own read notification %s", got, tc.newestID)
			}
			if list.Unread == nil || *list.Unread != tc.unread {
				t.Errorf("list unread count = %v; want %d regardless of page size", list.Unread, tc.unread)
			}
			var count struct {
				Unread *int `json:"unread_count"`
			}
			rec = request("/api/v1/notifications/unread-count", h.GetUnreadCount)
			if err := json.Unmarshal(rec.Body.Bytes(), &count); err != nil {
				t.Fatal(err)
			}
			if count.Unread == nil || *count.Unread != tc.unread {
				t.Errorf("unread count = %v; want %d", count.Unread, tc.unread)
			}

			for _, includeCounts := range []bool{true, false} {
				counts := jobStreamCounts{}
				if includeCounts {
					counts = readJobStreamCounts(t.Context(), h.DB, []string{tc.userID})(tc.userID)
				}
				rec := httptest.NewRecorder()
				stream := &jobStream{h: h, w: rec, flusher: rec, userID: tc.userID,
					lists: activeJobLists{database.JobSourceBackground: nil}}
				if err := stream.sendJobs(t.Context(), counts); err != nil {
					t.Fatal(err)
				}
				data := strings.TrimSuffix(strings.TrimPrefix(rec.Body.String(), "event: init\ndata: "), "\n\n")
				var payload map[string]json.RawMessage
				if err := json.Unmarshal([]byte(data), &payload); err != nil {
					t.Fatal(err)
				}
				raw, present := payload["unread_notifications"]
				if !includeCounts {
					if present {
						t.Errorf("jobs event without counts includes unread_notifications = %s", raw)
					}
					continue
				}
				var unread *int
				if !present || json.Unmarshal(raw, &unread) != nil || unread == nil || *unread != tc.unread {
					t.Errorf("jobs unread count = %s; want explicit integer %d", raw, tc.unread)
				}
			}
		})
	}
}
