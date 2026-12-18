package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

type recomputeJobContextKey int

const (
	recomputeJobRequestKey recomputeJobContextKey = iota
	recomputeJobInsertKey
)

// Observe the actual handler's database calls without changing its dependencies.
// Cancelling at INSERT tests the boundary between a request and an accepted job.
type recomputeJobTrace struct {
	cancelBeforeInsert bool
	cancelAfterInsert  context.CancelFunc
	stopDetached       bool
	insertResult       chan error
	detached           chan struct{}
	detachedOnce       sync.Once
}

func (tr *recomputeJobTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(recomputeJobRequestKey) == nil {
		tr.detachedOnce.Do(func() { close(tr.detached) })
		if tr.stopDetached {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			return cancelled
		}
	}
	if strings.Contains(data.SQL, "INSERT INTO background_jobs") {
		ctx = context.WithValue(ctx, recomputeJobInsertKey, true)
		if tr.cancelBeforeInsert {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			return cancelled
		}
	}
	return ctx
}

func (tr *recomputeJobTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(recomputeJobInsertKey) == true {
		tr.insertResult <- data.Err
		if data.Err == nil && tr.cancelAfterInsert != nil {
			tr.cancelAfterInsert()
		}
	}
}

func recomputeJobHandler(t *testing.T, tr *recomputeJobTrace) *Handler {
	t.Helper()
	config, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	tr.insertResult = make(chan error, 1)
	tr.detached = make(chan struct{})
	config.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Handler{DB: &database.DB{Pool: pool}}
}

func recomputeJobFixture(t *testing.T) (*pgxpool.Pool, string, string) {
	t.Helper()
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID); err != nil {
			t.Errorf("cleanup jobs: %v", err)
		}
	})
	activityID := insertTestActivityAt(t, pool, userID, time.Date(2034, 5, 6, 8, 0, 0, 0, time.UTC))
	return pool, userID, activityID
}

func recomputeJobRequest(h *Handler, ctx context.Context, userID, activityID string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Post("/api/v1/activities/{id}/recompute", h.RecomputeActivity)
	ctx = context.WithValue(ctx, middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, recomputeJobRequestKey, true)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+activityID+"/recompute?scope=auto_title", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestWriteRecomputeJobInsertError(t *testing.T) {
	activeSlot := &pgconn.PgError{Code: "23505", ConstraintName: "idx_bg_jobs_one_running"}
	for _, tt := range []struct {
		name       string
		err        error
		wantStatus int
	}{
		{name: "active_slot", err: activeSlot, wantStatus: http.StatusConflict},
		{name: "wrapped_active_slot", err: fmt.Errorf("insert job: %w", activeSlot), wantStatus: http.StatusConflict},
		{name: "other_unique_constraint", err: &pgconn.PgError{Code: "23505", ConstraintName: "background_jobs_pkey"}, wantStatus: http.StatusInternalServerError},
		{name: "lift_unique_constraint", err: &pgconn.PgError{Code: "23505", ConstraintName: "idx_bg_jobs_one_lift_recompute"}, wantStatus: http.StatusInternalServerError},
		{name: "unnamed_unique_constraint", err: &pgconn.PgError{Code: "23505"}, wantStatus: http.StatusInternalServerError},
		{name: "different_sqlstate", err: &pgconn.PgError{Code: "23503", ConstraintName: "idx_bg_jobs_one_running"}, wantStatus: http.StatusInternalServerError},
		{name: "database_error", err: errors.New("database unavailable"), wantStatus: http.StatusInternalServerError},
		{name: "cancelled_insert", err: context.Canceled, wantStatus: http.StatusInternalServerError},
		{name: "nil_error", wantStatus: http.StatusInternalServerError},
		{name: "typed_nil_error", err: (*pgconn.PgError)(nil), wantStatus: http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/synthetic-activity/recompute", nil)
			rec := httptest.NewRecorder()
			writeRecomputeJobInsertError(rec, req, tt.err)
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body = %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Errorf("Content-Type = %q, want application/problem+json", got)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			wantTitle, wantDetail := "Internal Error", "failed to create background job"
			if tt.wantStatus == http.StatusConflict {
				wantTitle, wantDetail = "Conflict", "activity recompute already running"
			}
			if body["status"] != float64(tt.wantStatus) || body["title"] != wantTitle || body["detail"] != wantDetail || body["instance"] != req.URL.Path {
				t.Errorf("unexpected problem detail: %s", rec.Body.String())
			}
			if _, ok := body["job_id"]; ok {
				t.Errorf("failed INSERT returned a job_id: %s", rec.Body.String())
			}
		})
	}
}

func TestRecomputeActivity_JobInsertFailure(t *testing.T) {
	for _, tt := range []struct {
		name          string
		cancelled     bool
		otherActivity bool
		wantStatus    int
		wantDetail    string
	}{
		{name: "active_same_activity", wantStatus: http.StatusConflict, wantDetail: "activity recompute already running"},
		{name: "active_other_activity", otherActivity: true, wantStatus: http.StatusConflict, wantDetail: "activity recompute already running"},
		{name: "cancelled_insert", cancelled: true, wantStatus: http.StatusInternalServerError, wantDetail: "failed to create background job"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, userID, activityID := recomputeJobFixture(t)
			db := &database.DB{Pool: pool}
			wantJobs := 0
			existingActivityID, existingJobID := activityID, ""
			if !tt.cancelled {
				// The active slot is per user and job type, even for different activities.
				if tt.otherActivity {
					existingActivityID = insertTestActivityAt(t, pool, userID, time.Date(2034, 5, 7, 8, 0, 0, 0, time.UTC))
				}
				var err error
				existingJobID, err = db.InsertBackgroundJob(context.Background(), userID, "activity_recompute", &existingActivityID, nil, 1)
				if err != nil {
					t.Fatal(err)
				}
				wantJobs = 1
			}
			tr := &recomputeJobTrace{cancelBeforeInsert: tt.cancelled, stopDetached: true}
			h := recomputeJobHandler(t, tr)
			rec := recomputeJobRequest(h, context.Background(), userID, activityID)
			select {
			case err := <-tr.insertResult:
				if tt.cancelled {
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("INSERT error = %v, want cancellation", err)
					}
				} else if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "23505" || pgErr.ConstraintName != "idx_bg_jobs_one_running" {
					t.Fatalf("INSERT error = %v, want active-slot unique constraint failure", err)
				}
			default:
				t.Fatal("handler did not attempt the job INSERT")
			}
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body = %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if _, ok := body["job_id"]; ok {
				t.Errorf("failed INSERT returned a job_id: %s", rec.Body.String())
			}
			if rec.Header().Get("Content-Type") != "application/problem+json" || body["detail"] != tt.wantDetail || body["status"] != float64(tt.wantStatus) {
				t.Errorf("want problem detail, got %s", rec.Body.String())
			}
			select {
			case <-tr.detached:
				t.Error("recompute made a detached database call after its job INSERT failed")
			case <-time.After(time.Second):
			}
			var jobs, running int
			if err := pool.QueryRow(context.Background(),
				`SELECT count(*), count(*) FILTER (WHERE status = 'running') FROM background_jobs WHERE user_id = $1`, userID).Scan(&jobs, &running); err != nil {
				t.Fatal(err)
			}
			if jobs != wantJobs || running != wantJobs {
				t.Errorf("jobs/running = %d/%d, want %d/%d (existing job unchanged)", jobs, running, wantJobs, wantJobs)
			}
			if existingJobID != "" {
				var entity string
				var current int64
				if err := pool.QueryRow(context.Background(),
					`SELECT entity_id, progress_current FROM background_jobs WHERE id = $1::uuid`, existingJobID).Scan(&entity, &current); err != nil {
					t.Fatal(err)
				}
				if entity != existingActivityID || current != 0 {
					t.Errorf("existing job changed: entity=%s progress=%d", entity, current)
				}
			}
		})
	}
}

func TestRecomputeActivity_AcceptedJobSurvivesRequestCancellation(t *testing.T) {
	pool, userID, activityID := recomputeJobFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := &recomputeJobTrace{cancelAfterInsert: cancel}
	h := recomputeJobHandler(t, tr)
	rec := recomputeJobRequest(h, ctx, userID, activityID)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body = %s", rec.Code, rec.Body.String())
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("request was not cancelled after the job INSERT")
	}
	var body struct {
		Status string `json:"status"`
		JobID  string `json:"job_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "running" || body.JobID == "" {
		t.Fatalf("accepted response = %+v, want running with persisted job ID", body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status, owner, entity, jobType string
		var current, total int64
		if err := pool.QueryRow(context.Background(),
			`SELECT status, user_id::text, entity_id, job_type, progress_current, progress_total
			 FROM background_jobs WHERE id = $1::uuid`, body.JobID).Scan(&status, &owner, &entity, &jobType, &current, &total); err != nil {
			t.Fatalf("accepted job is not persisted: %v", err)
		}
		if owner != userID || entity != activityID || jobType != "activity_recompute" || total != 1 {
			t.Fatalf("wrong persisted job: owner=%s entity=%s type=%s total=%d", owner, entity, jobType, total)
		}
		if status != "running" {
			if status != "completed" || current != 1 {
				t.Errorf("accepted job ended %s at progress %d, want completed/1", status, current)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("accepted job did not finish after request cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
