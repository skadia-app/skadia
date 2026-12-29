package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

type fakeAdminBestEffortsDB struct {
	users         []string
	forEachErr    error
	progress      []int64
	total         []int64
	metadata      [][]byte
	completed     bool
	completedFail bool
	completedErr  string
}

func (db *fakeAdminBestEffortsDB) ForEachUser(ctx context.Context, fn func(context.Context, string) error) error {
	for _, userID := range db.users {
		if err := fn(ctx, userID); err != nil {
			return err
		}
	}
	return db.forEachErr
}

func (db *fakeAdminBestEffortsDB) UpdateBackgroundJobProgress(_ context.Context, _ string, current int64) error {
	db.progress = append(db.progress, current)
	return nil
}

func (db *fakeAdminBestEffortsDB) UpdateBackgroundJobTotal(_ context.Context, _ string, total int64) error {
	db.total = append(db.total, total)
	return nil
}

func (db *fakeAdminBestEffortsDB) UpdateBackgroundJobMetadata(_ context.Context, _ string, metadata []byte) error {
	db.metadata = append(db.metadata, append([]byte(nil), metadata...))
	return nil
}

func (db *fakeAdminBestEffortsDB) CompleteBackgroundJob(_ context.Context, _ string, failed bool, errorText string) error {
	db.completed = true
	db.completedFail = failed
	db.completedErr = errorText
	return nil
}

type fakeAdminBestEffortsService struct {
	errByUser          map[string]error
	calls              []string
	checkpointActivity []string
}

func (svc *fakeAdminBestEffortsService) RecalcAll(_ context.Context, userID string, progressFn bestefforts.RecalcProgressFunc) error {
	return svc.RecalcAllFromCheckpoint(context.Background(), userID, "", progressFn)
}

func (svc *fakeAdminBestEffortsService) RecalcAllFromCheckpoint(ctx context.Context, userID, afterActivityID string, progressFn bestefforts.RecalcProgressFunc) error {
	svc.calls = append(svc.calls, userID)
	svc.checkpointActivity = append(svc.checkpointActivity, afterActivityID)
	if progressFn != nil {
		progressFn(ctx, bestefforts.RecalcProgress{
			Done:                    1,
			Total:                   2,
			LastProcessedActivityID: userID + "-activity",
		})
	}
	return svc.errByUser[userID]
}

func TestRunAllUsersBestEffortsRecalcMarksJobFailedWhenAUserRecalcFails(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"user-ok", "user-fail", "user-ok-2"}}
	svc := &fakeAdminBestEffortsService{errByUser: map[string]error{
		"user-fail": errors.New("boom"),
	}}

	runAllUsersBestEffortsRecalc(context.Background(), db, svc, "job-1")

	if !db.completed {
		t.Fatal("background job was not completed")
	}
	if !db.completedFail {
		t.Fatal("background job completed as successful, want failed")
	}
	if !strings.Contains(db.completedErr, "1 user recalc failed") || strings.Contains(db.completedErr, "user-fail") || !strings.Contains(db.completedErr, "boom") {
		t.Fatalf("completed error = %q", db.completedErr)
	}
	if got := strings.Join(svc.calls, ","); got != "user-ok,user-fail,user-ok-2" {
		t.Fatalf("RecalcAll calls = %s", got)
	}
	if len(db.total) != 1 || db.total[0] != 3 {
		t.Fatalf("total updates = %#v, want [3]", db.total)
	}
	if len(db.progress) == 0 || db.progress[len(db.progress)-1] != 3 {
		t.Fatalf("progress updates = %#v, want final attempted-user count 3", db.progress)
	}
	if len(db.metadata) == 0 {
		t.Fatal("metadata updates = none, want user/activity checkpoint")
	}
	var checkpoint map[string]any
	if err := json.Unmarshal(db.metadata[len(db.metadata)-1], &checkpoint); err != nil {
		t.Fatalf("unmarshal checkpoint: %v", err)
	}
	if checkpoint["last_user_id"] != "user-ok-2" || checkpoint["last_activity_id"] != "user-ok-2-activity" {
		t.Fatalf("checkpoint = %#v, want last user/activity", checkpoint)
	}
}

func TestRunAllUsersBestEffortsRecalcReportsUserAndIteratorErrors(t *testing.T) {
	db := &fakeAdminBestEffortsDB{
		users:      []string{"user-fail"},
		forEachErr: errors.New("scan failed"),
	}
	svc := &fakeAdminBestEffortsService{errByUser: map[string]error{
		"user-fail": errors.New("boom"),
	}}

	runAllUsersBestEffortsRecalc(context.Background(), db, svc, "job-1")

	if !db.completedFail {
		t.Fatal("background job completed as successful, want failed")
	}
	for _, want := range []string{"1 user recalc failed", "boom", "scan failed"} {
		if !strings.Contains(db.completedErr, want) {
			t.Fatalf("completed error = %q, want substring %q", db.completedErr, want)
		}
	}
	if strings.Contains(db.completedErr, "user-fail") {
		t.Fatalf("completed error leaks user id: %q", db.completedErr)
	}
}

func TestRunAllUsersBestEffortsRecalcFromCheckpointResumesCurrentUser(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"user-done", "user-current", "user-next"}}
	svc := &fakeAdminBestEffortsService{}

	runAllUsersBestEffortsRecalcFromCheckpoint(context.Background(), db, svc, "job-1", allUsersBestEffortsCheckpoint{
		LastUserID:     "user-current",
		LastActivityID: "activity-42",
		UserDone:       1,
		UserTotal:      3,
		DoneUsers:      1,
		TotalUsers:     3,
	})

	if got := strings.Join(svc.calls, ","); got != "user-current,user-next" {
		t.Fatalf("RecalcAll calls = %s, want user-current,user-next", got)
	}
	if len(svc.checkpointActivity) != 2 || svc.checkpointActivity[0] != "activity-42" || svc.checkpointActivity[1] != "" {
		t.Fatalf("checkpoint activities = %#v, want [activity-42 \"\"]", svc.checkpointActivity)
	}
}

func TestRunAllUsersBestEffortsRecalcFromCheckpointDoesNotSkipNewUserBeforeResumeMarker(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"user-new-before", "user-done", "user-current", "user-next"}}
	svc := &fakeAdminBestEffortsService{}

	runAllUsersBestEffortsRecalcFromCheckpoint(context.Background(), db, svc, "job-1", allUsersBestEffortsCheckpoint{
		LastUserID:     "user-current",
		LastActivityID: "activity-42",
		UserDone:       1,
		UserTotal:      3,
		DoneUsers:      1,
		TotalUsers:     3,
		DoneUserIDs:    []string{"user-done"},
	})

	if got := strings.Join(svc.calls, ","); got != "user-new-before,user-current,user-next" {
		t.Fatalf("RecalcAll calls = %s, want user-new-before,user-current,user-next", got)
	}
	if len(svc.checkpointActivity) != 3 || svc.checkpointActivity[0] != "" || svc.checkpointActivity[1] != "activity-42" || svc.checkpointActivity[2] != "" {
		t.Fatalf("checkpoint activities = %#v, want [\"\" activity-42 \"\"]", svc.checkpointActivity)
	}
}

func TestAllUsersBestEffortsResumesAfterFailures(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"first", "second", "active"}}
	svc := &fakeAdminBestEffortsService{}
	runAllUsersBestEffortsRecalcFromCheckpoint(t.Context(), db, svc, "job", allUsersBestEffortsCheckpoint{
		LastUserID: "active", LastActivityID: "previous", FailedUsers: 1, DoneUsers: 2,
	})
	if !db.completedFail || !strings.Contains(db.completedErr, "1 user recalc failed") || strings.Join(svc.calls, ",") != "active" || svc.checkpointActivity[0] != "previous" {
		t.Fatal(db.completedErr, svc.calls, svc.checkpointActivity)
	}
}

func TestAllUsersFirstCheckpointKeepsEarlierAccounts(t *testing.T) {
	db := &fakeAdminBestEffortsDB{users: []string{"new", "current"}}
	svc := &fakeAdminBestEffortsService{}
	updateAllUsersBestEffortsCheckpoint(t.Context(), db, "job", allUsersBestEffortsCheckpoint{
		LastUserID: "current", LastActivityID: "previous", UserDone: 1, UserTotal: 2, TotalUsers: 1,
	})
	checkpoint := bestEffortsCheckpointFromJob(database.BackgroundJob{Metadata: db.metadata[0]})
	runAllUsersBestEffortsRecalcFromCheckpoint(t.Context(), db, svc, "job", checkpoint)
	if strings.Join(svc.calls, ",") != "new,current" || svc.checkpointActivity[0] != "" || svc.checkpointActivity[1] != "previous" {
		t.Fatal(svc.calls, svc.checkpointActivity)
	}
}

func TestBestEffortsLockedProgress(t *testing.T) {
	env := newResumeTestEnv(t)
	writes := &statementLog{}
	pool, sw := strict.Open(t, writes)
	env.h.DB = &database.DB{Pool: pool, Accounts: sw}
	env.h.BestEfforts = &bestefforts.Service{Store: env.h.DB}
	now := time.Now()
	first := insertTestActivityAt(t, env.pool, env.userID, now)
	ctx := dbaccount.As(withUserAndAdmin(t.Context(), env.userID, false), env.userID)
	w := httptest.NewRecorder()
	env.h.RecalcBestEfforts(w, httptest.NewRequestWithContext(ctx, "POST", "/", nil))
	read := func(id string) database.BackgroundJob {
		t.Helper()
		job, err := env.h.DB.GetBackgroundJobByType(ctx, env.userID, "recalc_best_efforts", id)
		if err != nil || job == nil {
			t.Fatal(id, err)
		}
		return *job
	}
	check := func(id string, want int64) allUsersBestEffortsCheckpoint {
		t.Helper()
		if status := waitForJobEnd(t, pool, id); status != "completed" {
			t.Fatal(status)
		}
		job := read(id)
		if job.ProgressCurrent != want || job.ProgressTotal != want {
			t.Fatal(job.ProgressCurrent, job.ProgressTotal)
		}
		return bestEffortsCheckpointFromJob(job)
	}
	check(directJobID(t, w), 1)
	id, _ := env.insertRunningJob(t, "recalc_best_efforts")
	job := read(id)
	t.Run("shutdown after batch", func(t *testing.T) {
		var engine *tasks.Engine
		interrupted, accounts := strict.Open(t, queryHook{text: "activity_id != ALL", onStart: func() { engine.BeginShutdown(context.Background()) }})
		worker := newTestWorkerID()
		engine = startTestEngineAs(t, interrupted, worker, tasks.NewCatalog(), tasks.Hooks{})
		if _, err := env.pool.Exec(t.Context(), "UPDATE background_jobs SET worker_id=$1 WHERE id=$2", worker, id); err != nil {
			t.Fatal(err)
		}
		db := &database.DB{Pool: interrupted, Accounts: accounts}
		h := &Handler{DB: db, BestEfforts: &bestefforts.Service{Store: db}}
		h.resumeBestEffortsRecalc(job)
		deadline := time.Now().Add(10 * time.Second)
		for engine.LocalJobCount() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("worker did not stop")
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	job = read(id)
	if cp := bestEffortsCheckpointFromJob(job); job.Status != "running" || cp.LastActivityID != first || cp.UserDone != 1 || job.ProgressCurrent != 1 {
		t.Fatal(job.Status, cp, job.ProgressCurrent)
	}
	last := insertTestActivityAt(t, env.pool, env.userID, now.Add(time.Hour))
	const replace = "DELETE FROM best_efforts WHERE user_id = $1 AND activity_id = ANY"
	before := len(writes.containing(replace))
	env.h.resumeBestEffortsRecalc(job)
	if cp := check(id, 2); cp.LastActivityID != last || cp.UserDone != 2 || cp.UserTotal != 2 {
		t.Fatal(cp)
	}
	batch := writes.containing(replace)[before:]
	if len(batch) != 1 {
		t.Fatal(len(batch))
	}
	if ids, ok := batch[0].args[1].([]string); !ok || len(ids) != 1 || ids[0] != last {
		t.Fatal(batch[0].args)
	}
}
