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
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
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

func TestStoredEventIdentities(t *testing.T) {
	e := newResumeTestEnv(t)
	activity := insertMinimalActivity(t, e.db, e.userID)
	gear := insertGroupRefreshGear(t, e.pool, e.userID)
	doc := insertStoredGearDocument(t, e.pool, newActivityPhotoStorageTestFS(t, e.pool), e.userID, gear, "application/pdf", "manual.pdf", []byte("sample"))
	var file string
	if err := e.pool.QueryRow(t.Context(), "SELECT file_id FROM gear_documents WHERE id=$1", doc).Scan(&file); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]string{"target_id": doc, "file_id": file})
	if err != nil {
		t.Fatal(err)
	}
	logID, err := e.db.InsertImportLog(t.Context(), model.ImportLogEntry{UserID: e.userID, SourcePlatform: "manual", Status: "processing", Metadata: meta, ImportType: new("document")})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []dbaccount.Mode{dbaccount.Report, dbaccount.Strict} {
		pool, sw := strict.OpenProbe(t, mode, map[string]uint64{"conflicting work identity": 3})
		h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
		other := uuid.NewString()
		service := pmc.Service{DB: h.DB}
		if err := service.RecalculateUploadedActivity(t.Context(), activity, other); !errors.Is(err, dbaccount.ErrCrossed) {
			t.Fatal(err)
		}
		for _, msg := range []documentProcessedMessage{{DocID: doc, UserID: other, FileID: file}, {DocID: doc, UserID: e.userID, FileID: uuid.NewString()}} {
			data, err := json.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.HandleDocumentProcessedMessage(t.Context(), data); !errors.Is(err, dbaccount.ErrCrossed) {
				t.Fatal(err)
			}
		}
	}
	pool, sw := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: sw}}
	service := pmc.Service{DB: h.DB}
	if err := service.RecalculateUploadedActivity(t.Context(), activity, e.userID); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(documentProcessedMessage{DocID: doc, UserID: e.userID, FileID: file, Success: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"processing", "completed", "completed"} {
		var got string
		if err := e.pool.QueryRow(t.Context(), "SELECT status FROM import_log WHERE id=$1", logID).Scan(&got); err != nil || got != want {
			t.Fatal(got, err)
		}
		if err := h.HandleDocumentProcessedMessage(t.Context(), data); err != nil {
			t.Fatal(err)
		}
	}
}
