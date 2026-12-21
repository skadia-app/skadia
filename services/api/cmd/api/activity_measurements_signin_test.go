package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestActivityMeasurementsAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	cfg := &config.Config{
		JWTSecret:      strings.Repeat("ab", 32),
		JWTSecretBytes: []byte(strings.Repeat("a", 32)),
		AppURL:         "https://skadia.test",
	}
	st := settings.NewStoreForTest(map[string]string{
		"auth.api_keys_enabled": "true",
		"app.url":               cfg.AppURL,
	})
	rl := middleware.NewRateLimiter(t.Context())
	authH := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	h := &handler.Handler{DB: db, Settings: st}
	srv := httptest.NewServer(buildRouter(cfg, db, st, rl, authH, h, analyticshandler.NewHandler(db, nil), t.Context()))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 10 * time.Second

	request := func(t *testing.T, method, path, jwt, key string, payload any, status int) ([]byte, http.Header) {
		t.Helper()
		var input io.Reader
		if payload != nil {
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			input = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, input)
		if err != nil {
			t.Fatal(err)
		}
		if input != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		if method == http.MethodGet {
			req.Header.Set("If-None-Match", "*")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s %s: got HTTP %d, want %d", method, path, resp.StatusCode, status)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			t.Fatal(err)
		}
		return body, resp.Header
	}

	const password = "synthetic activity measurement integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	login := func() (account, token string) {
		t.Helper()
		account = uuid.NewString()
		username := "test_measurement_" + account[:8]
		email := username + "@example.test"
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users
			(id, username, email, password_hash, registration_source, email_verified, is_active)
			VALUES ($1, $2, $3, $4, 'test', true, true)`, account, username, email, hash); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := db.Pool.Exec(ctx, "DELETE FROM activities WHERE user_id = $1", account); err != nil {
				t.Errorf("delete synthetic activities: %v", err)
			}
			if _, err := db.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", account); err != nil {
				t.Errorf("delete synthetic user: %v", err)
			}
		})
		body, _ := request(t, http.MethodPost, "/api/v1/auth/login", "", "",
			map[string]string{"email": email, "password": password}, http.StatusOK)
		var session struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(body, &session); err != nil || session.Token == "" {
			t.Fatal("web login did not return a session token")
		}
		return account, session.Token
	}
	account, token := login()
	other, otherToken := login()

	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	activity := func(owner, sport string, offset time.Duration, parent *string) string {
		t.Helper()
		// Keep generated fixture IDs distinct and guarantee a letter to uppercase.
		id := "a" + uuid.NewString()[1:]
		at := start.Add(offset)
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities
			(id, user_id, sport_type, started_at, ended_at, is_indoor, parent_id)
			VALUES ($1, $2, $3, $4, $5, true, $6)`, id, owner, sport, at, at.Add(time.Minute), parent); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sample := func(offset time.Duration, heartRate int16) model.StreamPoint {
		return model.StreamPoint{Time: start.Add(offset), HeartRate: &heartRate}
	}
	seed := func(id string, pts ...model.StreamPoint) {
		t.Helper()
		if err := db.InsertStreams(t.Context(), id, pts); err != nil {
			t.Fatal(err)
		}
	}
	own := activity(account, "running", 0, nil)
	foreign := activity(other, "running", 0, nil)
	empty := activity(account, "running", 0, nil)
	parent := activity(account, "multisport", 0, nil)
	leg1 := activity(account, "running", 3*time.Second, &parent)
	leg2 := activity(account, "cycling", 5*time.Second, &parent)

	appID := uuid.New()
	namedField := "synthetic_" + appID.String()
	unknownField := "unknown_" + appID.String()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO developer_field_definitions
		(application_id, developer_data_index, field_definition_number, field_name, units)
		VALUES ($1, 0, 0, $2, 'C')`, appID[:], namedField); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, "DELETE FROM developer_field_definitions WHERE application_id = $1 AND field_name = $2", appID[:], namedField); err != nil {
			t.Errorf("delete synthetic developer field definition: %v", err)
		}
	})
	outside := sample(-2*time.Minute, 101)
	outside.DeveloperFields = map[string]any{namedField: 33.02, unknownField: 7}
	outside.DeveloperFieldsFormat = model.DeveloperFieldsFormatScaled
	inside := sample(10*time.Second, 102)
	glucose := 123.5
	inside.GlucoseMgDl = &glucose
	seed(own, outside, inside, sample(2*time.Minute, 103))
	seed(foreign, sample(10*time.Second, 201))
	seed(parent, sample(-2*time.Minute, 105))
	seed(leg1, sample(15*time.Second, 111), sample(16*time.Second, 112))
	seed(leg2, sample(14*time.Second, 122), sample(15*time.Second, 121))

	get := func(t *testing.T, id, endpoint, jwt, key string, status int) ([]byte, http.Header) {
		t.Helper()
		return request(t, http.MethodGet, "/api/v1/activities/"+id+"/"+endpoint, jwt, key, nil, status)
	}
	problem := func(t *testing.T, body []byte, headers http.Header, status int, detail, code string) {
		t.Helper()
		var got model.ProblemDetail
		if err := json.Unmarshal(body, &got); err != nil || headers.Get("Content-Type") != "application/problem+json" ||
			got.Status != status || got.Detail != detail || got.Code != code {
			t.Fatalf("unexpected problem: %s (%v)", body, err)
		}
	}
	streams := func(t *testing.T, id, mode string, want ...int16) []model.StreamResponse {
		t.Helper()
		body, headers := get(t, id, "streams"+mode, token, "", http.StatusOK)
		var points []model.StreamResponse
		if err := json.Unmarshal(body, &points); err != nil || points == nil || headers.Get("Content-Type") != "application/json" || headers.Get("ETag") != "" {
			t.Fatalf("unexpected streams response: %s (%v)", body, err)
		}
		var heartRates []int16
		for _, p := range points {
			if p.HeartRate == nil {
				t.Fatal("stream sample missing fixture heart rate")
			}
			heartRates = append(heartRates, *p.HeartRate)
		}
		if !slices.Equal(heartRates, want) {
			t.Fatalf("heart rates = %v, want %v", heartRates, want)
		}
		return points
	}

	t.Run("ownership-and-empty", func(t *testing.T) {
		for _, endpoint := range []string{"streams", "streams?values=effective", "streams?values=stored", "developer-fields"} {
			body, _ := get(t, own, endpoint, "", "", http.StatusUnauthorized)
			var denied map[string]string
			if err := json.Unmarshal(body, &denied); err != nil || denied["error"] != "missing or invalid Authorization header" {
				t.Fatalf("%s: unexpected unauthenticated response: %s", endpoint, body)
			}
			for _, tc := range [][2]string{{own, otherToken}, {uuid.NewString(), token}, {"not-a-uuid", token}} {
				body, headers := get(t, tc[0], endpoint, tc[1], "", http.StatusNotFound)
				problem(t, body, headers, http.StatusNotFound, "activity not found", "")
			}
			body, _ = get(t, empty, endpoint, token, "", http.StatusOK)
			if got := strings.TrimSpace(string(body)); got != "[]" {
				t.Fatalf("%s: empty activity returned %s, want []", endpoint, got)
			}
		}
		body, headers := get(t, own, "streams?values=bogus", token, "", http.StatusBadRequest)
		problem(t, body, headers, http.StatusBadRequest, "values must be effective or stored", "invalid_values")
		body, headers = get(t, own, "streams?values=bogus", otherToken, "", http.StatusNotFound)
		problem(t, body, headers, http.StatusNotFound, "activity not found", "")
	})

	t.Run("stored-effective-and-multisport", func(t *testing.T) {
		raw := streams(t, own, "?values=stored", 101, 102, 103)
		if _, marked := raw[0].DeveloperFields[model.DeveloperFieldsFormatKey]; marked || raw[0].DeveloperFields[namedField] != 33.02 {
			t.Fatalf("unexpected developer fields in stored response: %v", raw[0].DeveloperFields)
		}
		for _, query := range []string{"", "?values=effective"} {
			visible := streams(t, own, query, 102)
			if visible[0].GlucoseMgDl == nil || *visible[0].GlucoseMgDl != glucose {
				t.Fatal("effective response lost stored glucose sample")
			}
			streams(t, parent, query, 105)
		}
		legs := streams(t, parent, "?values=stored", 122, 111, 121, 112)
		if tie := start.Add(15 * time.Second); !legs[1].Time.Equal(tie) || !legs[2].Time.Equal(tie) {
			t.Fatal("stored result did not retain both equal-time leg samples")
		}
		streams(t, leg1, "?values=stored", 111, 112)
	})

	t.Run("uppercase-activity-id", func(t *testing.T) {
		const endpoint = "streams?values=effective"
		canonical, _ := get(t, own, endpoint, token, "", http.StatusOK)
		upper, _ := get(t, strings.ToUpper(own), endpoint, token, "", http.StatusOK)
		if !bytes.Equal(upper, canonical) {
			t.Fatalf("uppercase ID changed effective-window response: %s, want %s", upper, canonical)
		}
	})

	t.Run("developer-metadata", func(t *testing.T) {
		body, _ := get(t, own, "developer-fields", token, "", http.StatusOK)
		var fields []database.DeveloperFieldInfo
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		want := map[string]database.DeveloperFieldInfo{
			namedField:   {FieldKey: namedField, FieldName: namedField, Units: "C", AppID: hex.EncodeToString(appID[:])},
			unknownField: {FieldKey: unknownField, FieldName: unknownField},
		}
		if len(fields) != len(want) {
			t.Fatalf("unexpected developer fields: %v", fields)
		}
		for _, field := range fields {
			if field != want[field.FieldKey] {
				t.Fatalf("unexpected developer metadata: %+v", field)
			}
			delete(want, field.FieldKey)
		}
	})

	t.Run("api-key-scope", func(t *testing.T) {
		makeKey := func(scope string) string {
			t.Helper()
			body, _ := request(t, http.MethodPost, "/api/v1/auth/api-keys", token, "",
				map[string]any{"name": "Synthetic measurement scope", "scopes": []string{scope}}, http.StatusCreated)
			var issued struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(body, &issued); err != nil || issued.Key == "" {
				t.Fatal("API key creation did not return a credential")
			}
			return issued.Key
		}
		readKey := makeKey(middleware.ScopeActivitiesRead)
		uploadKey := makeKey(middleware.ScopeActivitiesUpload)
		for _, endpoint := range []string{"streams?values=stored", "developer-fields"} {
			want, _ := get(t, own, endpoint, token, "", http.StatusOK)
			got, _ := get(t, own, endpoint, "", readKey, http.StatusOK)
			if !bytes.Equal(got, want) {
				t.Fatalf("%s: read-scoped key did not see the same own data as the web session", endpoint)
			}
			body, headers := get(t, foreign, endpoint, "", readKey, http.StatusNotFound)
			problem(t, body, headers, http.StatusNotFound, "activity not found", "")
			body, _ = get(t, own, endpoint, "", uploadKey, http.StatusForbidden)
			var denied struct {
				Error          string   `json:"error"`
				RequiredScopes []string `json:"required_scopes"`
			}
			if err := json.Unmarshal(body, &denied); err != nil || denied.Error != "insufficient_scope" ||
				!slices.Contains(denied.RequiredScopes, middleware.ScopeActivitiesRead) {
				t.Fatalf("%s: unexpected scope denial: %s", endpoint, body)
			}
		}
	})
}
