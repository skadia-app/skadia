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
)

// A client request may not contain a takeover: only the server's takeover
// switches an account to the workshop journal.
func TestWorkshopRejectsClientTakeover(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	h := &Handler{DB: db}
	owner := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO users (id,username,email,email_verified,registration_source) VALUES ($1,$2,$3,true,'test')`,
		owner, "wsclient_"+owner[:8], owner[:8]+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, owner) })

	send := func(handle http.HandlerFunc, req database.WorkshopRequest) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/gear/workshop", strings.NewReader(string(body)))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, owner))
		rec := httptest.NewRecorder()
		handle(rec, r)
		return rec
	}
	rejected := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		var body struct {
			Error string `json:"error"`
		}
		if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Error != "workshop_server_operation" {
			t.Fatalf("expected 422 workshop_server_operation, got %d %s", rec.Code, rec.Body.String())
		}
	}
	state := func() (takenOver bool, operations int) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1 AND taken_over_at IS NOT NULL),
 (SELECT count(*) FROM workshop_operations WHERE user_id=$1)`, owner).Scan(&takenOver, &operations); err != nil {
			t.Fatal(err)
		}
		return takenOver, operations
	}
	takeover := func(revision string, at time.Time) database.WorkshopRequest {
		return database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []database.WorkshopChange{
			{Kind: "takeover", At: at, Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		}}
	}

	view, err := db.WorkshopView(ctx, owner, database.WorkshopQuery{})
	if err != nil {
		t.Fatal(err)
	}
	req := takeover(view.Revision, time.Now().UTC().Add(-time.Hour))
	// The digest of a valid server-side plan of the same request: the
	// commit is refused for its kind, not for a missing or stale digest.
	plan, err := db.PreviewWorkshop(ctx, owner, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Digest = plan.Digest
	rec := send(h.CommitWorkshop, req)
	if active, ops := state(); active || ops != 0 {
		t.Fatalf("account switched by a client commit (%d %s): taken over %v, %d operations", rec.Code, rec.Body.String(), active, ops)
	}
	rejected(rec)
	rejected(send(h.PreviewWorkshop, req))
	// A takeover hidden behind another change is refused as well.
	req.Changes = append([]database.WorkshopChange{{Kind: "zone", At: req.Changes[0].At.Add(-time.Minute), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)}}, req.Changes...)
	req.Changes[1].Order = 1
	rejected(send(h.CommitWorkshop, req))
	if active, ops := state(); active || ops != 0 {
		t.Fatalf("account switched by a client request: taken over %v, %d operations", active, ops)
	}

	// The server's takeover still switches the account.
	result, err := db.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{})
	if err != nil || result.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("server takeover %+v: %v", result, err)
	}
	if active, ops := state(); !active || ops != 1 {
		t.Fatalf("after the server takeover: taken over %v, %d operations", active, ops)
	}

	// Afterwards ordinary client changes go through, a takeover still does not.
	if view, err = db.WorkshopView(ctx, owner, database.WorkshopQuery{}); err != nil {
		t.Fatal(err)
	}
	rejected(send(h.CommitWorkshop, takeover(view.Revision, time.Now().UTC())))
	zone := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{
		{Kind: "zone", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
	}}
	rec = send(h.PreviewWorkshop, zone)
	var preview database.WorkshopPreview
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &preview) != nil || preview.Digest == "" {
		t.Fatalf("zone preview %d %s", rec.Code, rec.Body.String())
	}
	zone.Digest = preview.Digest
	if rec = send(h.CommitWorkshop, zone); rec.Code != http.StatusOK {
		t.Fatalf("zone commit %d %s", rec.Code, rec.Body.String())
	}
	if active, ops := state(); !active || ops != 2 {
		t.Fatalf("after the zone change: taken over %v, %d operations", active, ops)
	}
}
