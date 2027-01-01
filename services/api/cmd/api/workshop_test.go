package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestWorkshopRoutes(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	router := buildLiveTestRouter(t, db)
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,email_verified,registration_source,is_active) VALUES($1,$2,$3,true,'test',true)`, id, "ws_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
	session, err := auth.IssueJWT(id, false, true, false, 0, []byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/gear/workshop"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+session)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s, expected %d", method, path, rec.Code, rec.Body.String(), want)
		}
		return rec
	}
	rec := send(http.MethodGet, "", "", http.StatusOK)
	var view database.WorkshopView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.Revision != "0" || view.Activated {
		t.Fatalf("initial view %+v: %v", view, err)
	}
	for _, path := range []string{"?limit=500", "?from=2025-01-03&through=2025-01-01", "?from=2025-01-01&from=2025-01-02", "?thru=2025-01-01", "?kind=component", "?kind=Gear", "?kind=gear&kind=part", "?section=operations&order=newest", "?order=desc", "?typeGroup=bike.unknown_group", "?typeGroup=bike.chain&typeGroup=bike.tire", "?status=all"} {
		send(http.MethodGet, path, "", http.StatusUnprocessableEntity)
	}
	send(http.MethodGet, "?gear="+uuid.NewString(), "", http.StatusNotFound)
	for _, path := range []string{"?kind=gear", "?kind=part&limit=200", "?kind=", "?section=operations&order=desc&limit=5", "?section=operations&order=asc", "?typeGroup=bike.tire&kind=part", "?typeGroup=other", "?typeGroup=", "?status=available&kind=part"} {
		send(http.MethodGet, path, "", http.StatusOK)
	}
	send(http.MethodPost, "/preview", `{"invalid":true}`, http.StatusBadRequest)
	request := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
	}}
	body := func() string {
		b, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// Only the server switches an account to the workshop journal.
	send(http.MethodPost, "/preview", body(), http.StatusUnprocessableEntity)
	request.Digest = strings.Repeat("0", 64)
	send(http.MethodPost, "/commit", body(), http.StatusUnprocessableEntity)
	request.Digest = ""
	if takeover, err := db.RunWorkshopTakeover(t.Context(), id, database.WorkshopTakeoverOptions{}); err != nil || takeover.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover %+v: %v", takeover, err)
	}
	rec = send(http.MethodGet, "", "", http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || !view.Activated {
		t.Fatalf("view after takeover %+v: %v", view, err)
	}
	request = database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: []database.WorkshopChange{
		{Kind: "zone", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"Europe/Berlin"}`)},
	}}
	rec = send(http.MethodPost, "/preview", body(), http.StatusOK)
	var preview database.WorkshopPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil || preview.Digest == "" {
		t.Fatalf("preview %s: %v", rec.Body.String(), err)
	}
	request.Digest = preview.Digest
	request.Revision = "9"
	send(http.MethodPost, "/preview", body(), http.StatusConflict)
	send(http.MethodPost, "/commit", body(), http.StatusConflict)
	request.Revision = view.Revision
	send(http.MethodPost, "/commit", `{"invalid":true}`, http.StatusBadRequest)
	digest := request.Digest
	request.Digest = ""
	send(http.MethodPost, "/commit", body(), http.StatusUnprocessableEntity)
	request.Digest = strings.Repeat("0", len(digest))
	send(http.MethodPost, "/commit", body(), http.StatusConflict)
	request.Digest = digest
	rec = send(http.MethodPost, "/commit", body(), http.StatusOK)
	var result database.WorkshopResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.RequestID != request.RequestID || result.Revision == view.Revision || len(result.OperationIDs) != 1 {
		t.Fatalf("commit %s: %v", rec.Body.String(), err)
	}
	if replay := send(http.MethodPost, "/commit", body(), http.StatusOK); replay.Body.String() != rec.Body.String() {
		t.Fatalf("replayed commit %s, first %s", replay.Body.String(), rec.Body.String())
	}
	// The same request ID with a different body is a conflict, and a new
	// request against the old revision is stale.
	request.Changes[0].Data = json.RawMessage(`{"zone":"Europe/Paris"}`)
	send(http.MethodPost, "/commit", body(), http.StatusConflict)
	request.RequestID = uuid.NewString()
	send(http.MethodPost, "/commit", body(), http.StatusConflict)
	rec = send(http.MethodGet, "", "", http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.Revision != result.Revision || !view.Activated || view.Zone != "Europe/Berlin" {
		t.Fatalf("view after commit %+v: %v", view, err)
	}

	// Session only: no credentials are rejected with 401; an API key of the
	// same user is rejected with 403 even with every gear and activity scope,
	// because the routes are absent from the API key policy.
	token, err := auth.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	apiKey := "ska_" + token
	sum := sha256.Sum256([]byte(apiKey))
	if _, err := pool.Exec(t.Context(), `INSERT INTO user_api_keys (user_id,name,key_prefix,key_hash,scopes,expires_at) VALUES($1,'workshop',$2,$3,$4,$5)`,
		id, apiKey[:12], hex.EncodeToString(sum[:]),
		[]string{middleware.ScopeGearRead, middleware.ScopeGearWrite, middleware.ScopeActivitiesRead, middleware.ScopeActivitiesWrite},
		time.Now().UTC().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "", ""},
		{http.MethodPost, "/preview", body()},
		{http.MethodPost, "/commit", body()},
	} {
		for _, c := range []struct {
			header, value string
			want          int
		}{
			{"", "", http.StatusUnauthorized},
			{"Authorization", "Bearer " + apiKey, http.StatusForbidden},
			{"X-API-Key", apiKey, http.StatusForbidden},
		} {
			req := httptest.NewRequest(route.method, "/api/v1/gear/workshop"+route.path, strings.NewReader(route.body))
			req.Header.Set("Content-Type", "application/json")
			if c.header != "" {
				req.Header.Set(c.header, c.value)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("%s %s with %q: %d %s, expected %d", route.method, route.path, c.header, rec.Code, rec.Body.String(), c.want)
			}
		}
	}
	// The server's takeover and the one committed zone change.
	var requests int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM workshop_requests WHERE user_id=$1`, id).Scan(&requests); err != nil || requests != 2 {
		t.Fatalf("stored requests %d: %v", requests, err)
	}
}
