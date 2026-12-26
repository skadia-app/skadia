package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

type bestEffortsWebRequest func(*testing.T, string, string, string, string, any, int) []byte

func bestEffortsWebPool(t *testing.T, fixture *pgxpool.Pool) (*pgxpool.Pool, func(*testing.T)) {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	role := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	checkIdle := func(t *testing.T) {
		t.Helper()
		var session, effective, account string
		var directAccess bool
		if err := pool.QueryRow(t.Context(), `SELECT session_user, current_user,
			COALESCE(current_setting('app.current_user_id',true),''),
			has_any_column_privilege(current_user,'public.best_efforts','SELECT') OR
			has_any_column_privilege(current_user,'public.best_effort_exclusions','SELECT,INSERT') OR
			has_table_privilege(current_user,'public.best_effort_exclusions','DELETE')`).Scan(&session, &effective, &account, &directAccess); err != nil {
			t.Fatal(err)
		}
		if session != cfg.ConnConfig.User || effective != role || account != "" || directAccess {
			t.Fatal("the idle handler pool must use the restricted role without account data access")
		}
	}
	checkIdle(t)
	return pool, checkIdle
}

func bestEffortsWebRouter(t *testing.T, db *database.DB) bestEffortsWebRequest {
	t.Helper()
	pool, checkIdle := bestEffortsWebPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "true", "app.url": cfg.AppURL})
	rl := middleware.NewRateLimiter(t.Context())
	authH := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	// Authentication and API-key revalidation use the normal fixture pool;
	// feature requests must work through their restricted handler pool.
	h := &handler.Handler{DB: &database.DB{Pool: pool}, Settings: st}
	router := buildRouter(cfg, db, st, rl, authH, h, analyticshandler.NewHandler(db, nil), t.Context())
	return func(t *testing.T, method, path, jwt, key string, payload any, status int) []byte {
		t.Helper()
		var body []byte
		if payload != nil {
			var err error
			body, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if jwt != "" {
			req.Header.Set("Authorization", "Bearer "+jwt)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if got := res.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s %s: Cache-Control = %q, want no-store", method, path, got)
		}
		if res.Code != status {
			t.Fatalf("%s %s: got HTTP %d, want %d", method, path, res.Code, status)
		}
		checkIdle(t)
		return res.Body.Bytes()
	}
}

func bestEffortsWebLogin(t *testing.T, db *database.DB, request bestEffortsWebRequest, hash string) (string, string) {
	t.Helper()
	id := uuid.NewString()
	username := "test_effort_" + id[:8]
	email := username + "@example.test"
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users
		(id, username, email, password_hash, registration_source, email_verified, is_active)
		VALUES ($1, $2, $3, $4, 'test', true, true)`, id, username, email, hash); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, "DELETE FROM activities WHERE user_id = $1", id); err != nil {
			t.Errorf("delete synthetic activities: %v", err)
		}
		if _, err := db.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id); err != nil {
			t.Errorf("delete synthetic account: %v", err)
		}
	})
	body := request(t, http.MethodPost, "/api/v1/auth/login", "", "",
		map[string]string{"email": email, "password": bestEffortsFixturePassword}, http.StatusOK)
	var response struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Token == "" {
		t.Fatal("web login did not return a session token")
	}
	return id, response.Token
}

const bestEffortsFixturePassword = "synthetic best effort integration fixture"

func seedBestEffortActivity(t *testing.T, db *database.DB, account string, at time.Time, elapsed int, secondCategory bool) string {
	t.Helper()
	activity := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO activities (id,user_id,sport_type,started_at)
		VALUES ($1,$2,'running',$3)`, activity, account, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO best_efforts (user_id,activity_id,category,sport_group,elapsed_time_s,achieved_at)
		VALUES ($1,$2,'dist_5km','running',$3,$4)`, account, activity, elapsed, at); err != nil {
		t.Fatal(err)
	}
	if secondCategory {
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO best_efforts (user_id,activity_id,category,sport_group,elapsed_time_s,achieved_at)
			VALUES ($1,$2,'dist_10km','running',$3,$4)`, account, activity, elapsed*2, at); err != nil {
			t.Fatal(err)
		}
	}
	return activity
}

func TestBestEffortsAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	request := bestEffortsWebRouter(t, db)
	hash, err := argon2id.CreateHash(bestEffortsFixturePassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	first, token := bestEffortsWebLogin(t, db, request, hash)
	second, otherToken := bestEffortsWebLogin(t, db, request, hash)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ownIDs []string
	for i, elapsed := range []int{1000, 1015, 1040, 1060, 1080} {
		ownIDs = append(ownIDs, seedBestEffortActivity(t, db, first, base.AddDate(i-1, 0, 0), elapsed, i < 4))
	}
	other := seedBestEffortActivity(t, db, second, base, 800, false)
	activityPath := func(id string) string { return "/api/v1/activities/" + id + "/best-efforts" }
	const records = "/api/v1/personal-records"
	const exclusions = "/api/v1/best-effort-exclusions"
	get := func(t *testing.T, path, bearer string) []byte {
		t.Helper()
		return request(t, http.MethodGet, path, bearer, "", nil, http.StatusOK)
	}
	t.Run("ranking and optional percentiles", func(t *testing.T) {
		var got struct {
			Ranked     []database.BestEffortRanked `json:"best_efforts"`
			NearMisses []database.NearMiss         `json:"near_misses"`
		}
		body := get(t, activityPath(ownIDs[1]), token)
		if err := json.Unmarshal(body, &got); err != nil || len(got.Ranked) != 2 || len(got.NearMisses) != 2 {
			t.Fatalf("unexpected activity detail: %s (%v)", body, err)
		}
		for _, row := range got.Ranked {
			if row.UserID != first || row.Rank != 2 || (row.Category == "dist_5km" && (row.Percentile == nil || *row.Percentile != 0.75)) ||
				(row.Category == "dist_10km" && row.Percentile != nil) {
				t.Fatalf("unexpected ranked row %+v", row)
			}
		}
		for _, near := range got.NearMisses {
			if near.Category == "dist_5km" && near.DiffSeconds != 15 {
				t.Fatalf("unexpected near miss %+v", near)
			}
		}
		for _, id := range []string{other, uuid.NewString()} {
			if body := bytes.TrimSpace(get(t, activityPath(id), token)); string(body) != `{"best_efforts":[],"near_misses":[]}` {
				t.Fatalf("unexpected empty activity detail: %s", body)
			}
		}
	})
	t.Run("year and history contracts", func(t *testing.T) {
		var ranked []database.BestEffortRanked
		if body := get(t, records+"?year=2026&sport_group=running", token); json.Unmarshal(body, &ranked) != nil || len(ranked) != 2 {
			t.Fatalf("unexpected annual records: %s", body)
		}
		for _, row := range ranked {
			if row.ActivityID != ownIDs[1] || row.Rank != 1 || row.UserID != first {
				t.Fatalf("unexpected annual rank: %+v", row)
			}
		}
		var history []database.PRHistoryEntry
		path := records + "/history?category=dist_5km&sport_group=running"
		if body := get(t, path, token); json.Unmarshal(body, &history) != nil || len(history) != len(ownIDs) {
			t.Fatalf("unexpected history: %s", body)
		}
		for i, row := range history {
			if row.ActivityID != ownIDs[i] || row.Rank != i+1 {
				t.Fatalf("unexpected history row: %+v", row)
			}
		}
		if body := get(t, path, otherToken); json.Unmarshal(body, &history) != nil || len(history) != 1 || history[0].ActivityID != other {
			t.Fatalf("unexpected independent account history: %s", body)
		}
	})
	t.Run("independent account exclusions", func(t *testing.T) {
		add := func(bearer, activity string, status int) {
			t.Helper()
			request(t, http.MethodPost, exclusions, bearer, "", map[string]string{"activity_id": activity, "category": "__all__"}, status)
		}
		add(token, ownIDs[1], http.StatusNoContent)
		add(token, ownIDs[1], http.StatusNoContent)
		add(otherToken, other, http.StatusNoContent)
		add(token, other, http.StatusNotFound)
		add(token, uuid.NewString(), http.StatusNotFound)
		request(t, http.MethodDelete, exclusions+"/"+other+"/__all__", token, "", nil, http.StatusNoContent)
		var rows []database.BestEffortExclusion
		if body := get(t, exclusions, otherToken); json.Unmarshal(body, &rows) != nil || len(rows) != 1 || rows[0].ActivityID != other {
			t.Fatalf("unexpected independent account exclusions: %s", body)
		}
		if body := get(t, exclusions, token); json.Unmarshal(body, &rows) != nil || len(rows) != 1 || rows[0].ActivityID != ownIDs[1] {
			t.Fatalf("unexpected own exclusions: %s", body)
		}
		for range 2 {
			request(t, http.MethodDelete, exclusions+"/"+ownIDs[1]+"/__all__", token, "", nil, http.StatusNoContent)
		}
		if body := bytes.TrimSpace(get(t, exclusions, token)); string(body) != "[]" {
			t.Fatalf("unexpected empty exclusions: %s", body)
		}
	})
	t.Run("session and key boundaries", func(t *testing.T) {
		request(t, http.MethodGet, activityPath(ownIDs[1]), "", "", nil, http.StatusUnauthorized)
		body := request(t, http.MethodPost, "/api/v1/auth/api-keys", token, "",
			map[string]any{"name": "Synthetic record scope", "scopes": []string{middleware.ScopeActivitiesRead}}, http.StatusCreated)
		var issued struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(body, &issued); err != nil || issued.Key == "" {
			t.Fatal("activity read key was not issued")
		}
		if got := request(t, http.MethodGet, activityPath(ownIDs[1]), "", issued.Key, nil, http.StatusOK); !bytes.Equal(got, get(t, activityPath(ownIDs[1]), token)) {
			t.Fatal("session and activity key differed for the same account")
		}
		request(t, http.MethodGet, records, "", issued.Key, nil, http.StatusForbidden)
		request(t, http.MethodGet, exclusions, "", issued.Key, nil, http.StatusForbidden)
	})
}
