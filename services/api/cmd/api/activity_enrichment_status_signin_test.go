package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEnrichmentStatusAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	account := uuid.NewString()
	activity := uuid.NewString()
	username := "test_enrichment_" + account[:8]
	email := username + "@example.test"
	const password = "synthetic enrichment status integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
  INSERT INTO users (id, username, email, password_hash, registration_source, email_verified, is_active)
  VALUES ($1, $2, $3, $4, 'test', true, true)
 `, account, username, email, hash); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, "DELETE FROM activities WHERE id=$1 AND user_id=$2", activity, account); err != nil {
			t.Errorf("delete synthetic activity: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, "DELETE FROM users WHERE id=$1", account); err != nil {
			t.Errorf("delete synthetic user: %v", err)
		}
	})
	if _, err := db.Pool.Exec(t.Context(), `
  INSERT INTO activities (id, user_id, sport_type, started_at, enrichment_status)
  VALUES ($1, $2, 'hiking', $3, 'processing')
 `, activity, account, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	const message = "synthetic persisted summit error"
	if _, err := db.Pool.Exec(t.Context(), `
  INSERT INTO enrichment_errors (activity_id, module, error_message)
  VALUES ($1, 'summits', $2)
 `, activity, message); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO activity_enrichment_meta (activity_id, path, resample_spacing_m)
		VALUES ($1, 'graph', 5)
	`, activity); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(buildLiveTestRouter(t, db))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 10 * time.Second

	payload, err := json.Marshal(map[string]string{"email": email, "password": password})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/v1/auth/login", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	login, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer login.Body.Close()
	var session struct {
		Token string `json:"token"`
	}
	if login.StatusCode != http.StatusOK || json.NewDecoder(login.Body).Decode(&session) != nil || session.Token == "" {
		t.Fatalf("web login: expected successful session, got HTTP %d", login.StatusCode)
	}

	get := func(t *testing.T, id, endpoint string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/activities/"+id+"/"+endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+session.Token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	t.Run("owned-persisted-error", func(t *testing.T) {
		resp := get(t, activity, "enrichment-status")
		var body struct {
			Status  string                         `json:"enrichment_status"`
			Modules []model.EnrichmentModuleStatus `json:"modules"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil || body.Status != "processing" {
			t.Fatalf("owned response: HTTP %d, status %q", resp.StatusCode, body.Status)
		}
		for _, module := range body.Modules {
			if module.Name == "summits" && module.Status == "error" && module.Error == message && module.Count == 0 {
				return
			}
		}
		t.Fatal("owned response omitted the persisted module error")
	})
	t.Run("unknown", func(t *testing.T) {
		resp := get(t, uuid.NewString(), "enrichment-status")
		var problem model.ProblemDetail
		if resp.StatusCode != http.StatusNotFound || json.NewDecoder(resp.Body).Decode(&problem) != nil || problem.Detail != "activity not found" {
			t.Fatalf("unknown activity: HTTP %d, detail %q", resp.StatusCode, problem.Detail)
		}
	})
	t.Run("track-summary", func(t *testing.T) {
		resp := get(t, activity, "track-summary")
		var body struct {
			GraphSnapUsed *bool `json:"graph_snap_used"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil ||
			body.GraphSnapUsed == nil || !*body.GraphSnapUsed || resp.Header.Get("ETag") == "" {
			t.Fatalf("own track summary: HTTP %d, no graph path or validator", resp.StatusCode)
		}
		missing := get(t, uuid.NewString(), "track-summary")
		var problem model.ProblemDetail
		if missing.StatusCode != http.StatusNotFound || json.NewDecoder(missing.Body).Decode(&problem) != nil ||
			problem.Detail != "activity not found" || missing.Header.Get("Cache-Control") != "no-store" ||
			missing.Header.Get("ETag") != "" {
			t.Fatalf("unknown track summary: HTTP %d, detail %q, headers %v", missing.StatusCode, problem.Detail, missing.Header)
		}
	})
}
