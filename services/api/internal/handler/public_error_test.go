package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestPublicErrorText(t *testing.T) {
	pool, sw := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: sw}
	fixture := testdb.Open(t)
	user := insertTestUser(t, fixture)
	ctx := dbaccount.As(t.Context(), user)
	_, cause := pool.Exec(ctx, "SELECT CAST('sample-value' AS integer)")
	if cause == nil || !strings.Contains(cause.Error(), "sample-value") {
		t.Fatal("expected a conversion diagnostic", cause)
	}
	wrapped := fmt.Errorf("query: %w", cause)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	rec := httptest.NewRecorder()
	writeTrimError(rec, req, "", errors.Join(activityedit.ErrTrimOutsideWindow, wrapped))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), trimOutsideWindowCode) || !strings.Contains(rec.Body.String(), "internal error") || strings.Contains(rec.Body.String(), "sample-value") {
		t.Fatal(rec.Body)
	}
	rec = httptest.NewRecorder()
	writeFusionTxError(rec, req, wrapped, publicerr.Text(wrapped))
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "sample-value") {
		t.Fatal(rec.Body)
	}

	id, err := db.InsertBackgroundJob(ctx, user, "recompute", nil, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	testdb.CleanupUserJobs(t, fixture, user)
	if err = db.CompleteBackgroundJobWithOptions(ctx, id, true, wrapped.Error(), database.CompleteJobOptions{SuppressFailureNotification: true}); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		var text string
		if err := fixture.QueryRow(ctx, "SELECT error FROM background_jobs WHERE id=$1", id).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := read(); text != "internal error" {
		t.Fatal(text)
	}
	for _, msg := range []string{cause.Error(), "ordinary job detail", "cancelled", "enrichment backfill failed for 1 of 2 activities"} {
		if _, err = fixture.Exec(ctx, "UPDATE background_jobs SET error=$1 WHERE id=$2", msg, id); err != nil {
			t.Fatal(err)
		}
		job, err := db.GetBackgroundJobByType(ctx, user, "recompute", id)
		if err != nil || job == nil {
			t.Fatal(err)
		}
		jobs := activeJobLists{database.JobSourceBackground: {*job}}
		want := msg
		if msg == cause.Error() {
			want = "internal error"
		}
		for _, v := range []any{jobs.sorted(), tasks.Schedule{LastError: job.Error}, tasks.Run{Error: job.Error}} {
			b, err := json.Marshal(v)
			if err != nil || !strings.Contains(string(b), want) || strings.Contains(string(b), "sample-value") {
				t.Fatal(string(b), err)
			}
		}
		if read() != msg {
			t.Fatal("output changed job")
		}
	}
}

func TestPublicConfirmationText(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	w := httptest.NewRecorder()
	if !writeZoneConfirmationRequired(w, r, database.ErrPrivacyZoneConfirmationRequired) || w.Code != 409 || !strings.Contains(w.Body.String(), "active privacy zone") || !strings.Contains(w.Body.String(), "segment_publish_privacy_confirmation_required") {
		t.Fatal(w.Body)
	}
	w = httptest.NewRecorder()
	if !writeRuleSaveError(w, r, database.ErrInvalidRuleSchedule) || w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_task_schedule") {
		t.Fatal(w.Body)
	}
	if text := publicerr.Text(database.ErrInvalidRuleSchedule); text != "invalid rule reference: task_schedule" {
		t.Fatal(text)
	}
}
