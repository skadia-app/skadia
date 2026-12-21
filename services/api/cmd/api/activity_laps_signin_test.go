package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestActivityLapsAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID, activityID := uuid.NewString(), uuid.NewString()
	username := "test_laps_" + userID[:8]
	email := username + "@example.test"
	const password = "synthetic activity-laps integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO users (id, username, email, password_hash, registration_source, email_verified, is_active)
		VALUES ($1, $2, $3, $4, 'test', true, true)
	`, userID, username, email, hash); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, "DELETE FROM activities WHERE id=$1 AND user_id=$2", activityID, userID); err != nil {
			t.Errorf("delete synthetic activity: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, "DELETE FROM users WHERE id=$1", userID); err != nil {
			t.Errorf("delete synthetic user: %v", err)
		}
	})
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'hiking', $3)
	`, activityID, userID, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)); err != nil {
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
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/v1/auth/login", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("web login: status %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var session struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&session); err != nil || session.Token == "" {
		t.Fatal("web login did not return a session token")
	}

	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/v1/activities/"+activityID+"/laps", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+session.Token)
	lapsResp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer lapsResp.Body.Close()
	if lapsResp.StatusCode != http.StatusOK {
		t.Fatalf("own activity laps: status %d, want %d", lapsResp.StatusCode, http.StatusOK)
	}
	var laps []model.LapResponse
	if err := json.NewDecoder(lapsResp.Body).Decode(&laps); err != nil {
		t.Fatal(err)
	}
	if laps == nil || len(laps) != 0 {
		t.Fatalf("own activity without laps: want an empty array, got %v", laps)
	}
}
