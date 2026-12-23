package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Only a request its client closed stays without a log entry and an answer.
func TestWorkshopResponseServerErrors(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	closed, closeRequest := context.WithCancel(t.Context())
	closeRequest()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for name, tc := range map[string]struct {
		ctx   context.Context
		err   error
		quiet bool
	}{
		"closed by the client":         {closed, fmt.Errorf("read: %w", context.Canceled), true},
		"failure before the close":     {closed, errors.New("broken row"), false},
		"cancelled by the server":      {t.Context(), context.Canceled, false},
		"timeout of the request":       {expired, context.DeadlineExceeded, false},
		"timeout with a closed client": {closed, context.DeadlineExceeded, false},
	} {
		logged.Reset()
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(tc.ctx, http.MethodGet, "/api/v1/gear/workshop", nil)
		workshopResponse(rec, r, nil, tc.err)
		if quiet := rec.Body.Len() == 0 && logged.Len() == 0; quiet != tc.quiet {
			t.Errorf("%s: quiet %v, body %q, log %q", name, quiet, rec.Body, &logged)
		}
		if !tc.quiet && rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status %d", name, rec.Code)
		}
		if handled := writeWorkshopConflict(httptest.NewRecorder(), r, tc.err); handled != tc.quiet {
			t.Errorf("%s: older route handled %v", name, handled)
		}
	}
}

// A refused change names what it violates; a conflict names an import only
// while one is recorded as running.
func TestWorkshopRefusalReasons(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	h := &Handler{DB: db}
	owner := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`,
		owner, "wsreason_"+owner[:8], owner[:8]+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })
	preview := func(revision string, changes ...database.WorkshopChange) (status int, code string, details map[string]any) {
		t.Helper()
		body, err := json.Marshal(database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: changes})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/gear/workshop/preview", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		h.PreviewWorkshop(rec, r.WithContext(context.WithValue(ctx, middleware.UserIDKey, owner)))
		var answer struct {
			Error   string         `json:"error"`
			Details map[string]any `json:"details"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		return rec.Code, answer.Error, answer.Details
	}
	zone := database.WorkshopChange{Kind: "zone", At: time.Now().UTC().Add(-time.Minute), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)}
	refused := func(want, revision string, changes ...database.WorkshopChange) {
		t.Helper()
		if status, code, details := preview(revision, changes...); status != http.StatusUnprocessableEntity || code != "workshop_invalid" || details["reason"] != want {
			t.Errorf("want %s: %d %s %v", want, status, code, details)
		}
	}
	view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	refused(database.WorkshopInvalidInactive, view.Revision, zone)
	if result, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || result.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover %+v: %v", result, err)
	}
	if view, err = db.WorkshopView(ctx, owner, database.WorkshopQuery{}); err != nil {
		t.Fatal(err)
	}
	future, broken := zone, zone
	future.At = time.Now().Add(time.Hour)
	broken.Data = json.RawMessage(`{"zone":7}`)
	refused(database.WorkshopInvalidTime, view.Revision, future)
	refused(database.WorkshopInvalidData, view.Revision, broken)
	refused(database.WorkshopInvalidRequest, view.Revision)
	refused(database.WorkshopInvalidTooMany, view.Revision, make([]database.WorkshopChange, database.MaxWorkshopChanges+1)...)
	// A contradicted entry is named in the details.
	part, at := database.WorkshopRef{Kind: "part", LocalRef: "part"}, time.Now().UTC().Add(-time.Second)
	create := database.WorkshopChange{Kind: "create", At: at, Target: part, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)}
	request := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{create,
		{Kind: "status", At: at, Order: 1, Target: part, Data: json.RawMessage(`{"state":"consumed"}`)}}}
	planned, err := db.PreviewWorkshop(ctx, owner, request)
	if err != nil {
		t.Fatal(err)
	}
	request.Digest = planned.Digest
	recorded, err := db.CommitWorkshop(ctx, owner, request)
	if err != nil {
		t.Fatal(err)
	}
	stored := database.WorkshopChange{Kind: "status", At: at.Add(time.Millisecond), Target: database.WorkshopRef{Kind: "part", ID: recorded.References["part"].ID}, Data: json.RawMessage(`{"state":"stored"}`)}
	if status, _, details := preview(recorded.Revision, stored); status != http.StatusUnprocessableEntity || details["reason"] != database.WorkshopInvalidHistory ||
		details["partId"] != stored.Target.ID || details["operationId"] != recorded.OperationIDs[1] {
		t.Errorf("contradicted entry: %d %v", status, details)
	}

	stale := func(running any) {
		t.Helper()
		if status, code, details := preview("outdated", zone); status != http.StatusConflict || code != "workshop_changed" || details["running"] != running {
			t.Errorf("want running %v: %d %s %v", running, status, code, details)
		}
	}
	stale(nil)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO garmin_import_jobs(user_id,status,source_path,started_at) VALUES($1,'running','import',now()-interval '3 hours')`, owner); err != nil {
		t.Fatal(err)
	}
	stale(nil)
	if _, err := db.Pool.Exec(ctx, `UPDATE garmin_import_jobs SET started_at=now() WHERE user_id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	stale("import")

	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/gear/workshop", nil)
	workshopResponse(rec, r, nil, database.ErrWorkshopBusy)
	if rec.Code != http.StatusConflict || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "workshop_busy") {
		t.Errorf("busy: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	if !writeWorkshopConflict(rec, r, database.ErrWorkshopBusy) || rec.Header().Get("Retry-After") != "1" || !strings.Contains(rec.Body.String(), `"retry_after":1`) {
		t.Errorf("busy on a route outside the workshop: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}
