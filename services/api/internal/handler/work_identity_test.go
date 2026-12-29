package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func directJobID(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var response struct {
		ID string `json:"job_id"`
	}
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.ID == "" {
		t.Fatalf("job start: %d %s", rec.Code, rec.Body.String())
	}
	return response.ID
}

func TestLeaseWorkIdentity(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		env := newResumeTestEnv(t)
		asserted := env.userID
		var reports map[string]uint64
		if conflict {
			asserted = uuid.NewString()
			reports = map[string]uint64{"conflicting work identity": 1}
		}
		pool, sw := strict.OpenProbe(t, dbaccount.Strict, reports)
		h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
		kind := database.JobTypeValueCheck
		params, err := json.Marshal(database.UserLeaseJobParams{UserID: asserted})
		if err != nil {
			t.Fatal(err)
		}
		id, ok, err := env.db.InsertLeaseJob(t.Context(), env.userID, kind, params)
		if !ok || err != nil {
			t.Fatal(err)
		}
		job, err := h.DB.ClaimUserLeaseJob(t.Context(), "worker", env.userID, []string{kind}, time.Minute)
		if err != nil || job == nil {
			t.Fatal(err)
		}
		r := newLeaseJobRunner(h)
		ran := false
		r.handlers = map[string]leaseJobRunFunc{kind: func(ctx context.Context, h *Handler, j *database.LeaseJob, worker string, ttl time.Duration) error {
			ran = true
			var actual string
			if err := pool.QueryRow(ctx, "SELECT current_setting('app.current_user_id')").Scan(&actual); err != nil || actual != env.userID {
				t.Fatalf("owner %q: %v", actual, err)
			}
			if err := h.DB.AdvanceLeaseJob(ctx, j.ID, "other", "", 0, ttl); !errors.Is(err, database.ErrLeaseLost) {
				t.Fatal(err)
			}
			return h.DB.CompleteLeaseJob(ctx, j.ID, worker, database.LeaseJobCompletion{Notify: silentLeaseJob})
		}}
		r.run(t.Context(), job, "worker")
		want := "completed"
		if conflict {
			want = "failed"
		}
		if got, _, _, _ := env.jobState(t, id); got != want || ran == conflict {
			t.Fatalf("ran=%t status=%s", ran, got)
		}
	}
}

func TestSegmentWorkIdentity(t *testing.T) {
	e := newImportedLiftEnv(t)
	id := e.queueFinishRun(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	ctx := dbaccount.System(t.Context(), dbaccount.Jobs)
	claim, err := h.DB.ClaimNextSegmentRecalculationActivity(ctx, h.DB.WorkerID(), time.Minute)
	if err != nil || claim == nil || claim.RunID != id {
		t.Fatal(claim, err)
	}
	otherPool, otherSwitch := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"conflicting work identity": 1})
	other := &Handler{DB: &database.DB{Pool: otherPool, Accounts: otherSwitch}}
	wrong := *claim
	wrong.UserID = uuid.NewString()
	if err := other.recomputeSegmentEffortsForActivityInRun(ctx, wrong); !errors.Is(err, dbaccount.ErrCrossed) {
		t.Fatal(err)
	}
	stale := *claim
	stale.ClaimToken = uuid.NewString()
	if err := h.recomputeSegmentEffortsForActivityInRun(ctx, stale); !errors.Is(err, database.ErrSegmentValidation) {
		t.Fatalf("stale claim: %v", err)
	}
	h.processSegmentRecalculationActivity(ctx, *claim)
	e.wantRun(t, "after claim", id, "completed", true)
}

func TestResumeRankWorkIdentity(t *testing.T) {
	env := newResumeTestEnv(t)
	id, _ := env.insertRankRefreshJob(t)
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	h.ResumeJob(tasks.LegacyJob{ID: id, UserID: env.userID, JobType: "segment_recompute"})
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		status, _, _, _ := env.jobState(t, id)
		if status == "completed" {
			return
		}
		if status != "running" || time.Since(start) > 5*time.Second {
			t.Fatal(status)
		}
	}
}
