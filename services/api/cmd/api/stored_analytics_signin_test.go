package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestStoredAnalyticsAndReadinessAfterWebSignIn(t *testing.T) {
	ownerDB := &database.DB{Pool: testdb.Open(t)}
	restrictedPool, checkIdle := accountProfileReadTestPool(t, ownerDB.Pool)
	cfg := &config.Config{
		JWTSecret:      strings.Repeat("cd", 32),
		JWTSecretBytes: []byte(strings.Repeat("c", 32)),
		AppURL:         "https://skadia.test",
	}
	st := settings.NewStoreForTest(map[string]string{
		"app.url":               cfg.AppURL,
		"auth.api_keys_enabled": "true",
	})
	rl := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(ownerDB, cfg, st, &auth.Mailer{}, rl, t.Context())
	fakeInv := &event.FakeInvalidator{}
	// Auth uses ownerDB; stored analytics and readiness GET handlers run on the
	// restricted pool whose idle role has neither app.current_user_id nor direct
	// privileges on user_readiness_preferences or users.
	restrictedDB := &database.DB{Pool: restrictedPool}
	h := &handler.Handler{DB: restrictedDB, Settings: st, AnalyticsInvalidator: fakeInv}
	analyticsH := analyticshandler.NewHandler(restrictedDB, fakeInv)
	router := buildRouter(cfg, ownerDB, st, rl, login, h, analyticsH, t.Context())

	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := ownerDB.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	request := func(t *testing.T, method, path, token, key string, payload any, status int) *httptest.ResponseRecorder {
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
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d; body=%s", method, path, res.Code, status, res.Body.String())
		}
		if method == http.MethodGet {
			checkIdle(t)
		}
		return res
	}

	const password = "synthetic stored analytics fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	signIn := func(prefix string) (string, string) {
		t.Helper()
		id := uuid.NewString()
		username := prefix + "_" + id[:8]
		email := username + "@example.test"
		exec(t, `INSERT INTO users (id, username, email, password_hash, registration_source, email_verified, is_active)
			VALUES ($1, $2, $3, $4, 'test', true, true)`, id, username, email, hash)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, q := range []string{
				`DELETE FROM user_daily_features WHERE user_id = $1`,
				`DELETE FROM analytics_cache WHERE user_id = $1`,
				`DELETE FROM user_readiness_preferences WHERE user_id = $1`,
				`DELETE FROM activities WHERE user_id = $1`,
				`DELETE FROM users WHERE id = $1`,
			} {
				if _, err := ownerDB.Pool.Exec(ctx, q, id); err != nil {
					t.Errorf("cleanup %s: %v", q, err)
				}
			}
		})
		res := request(t, http.MethodPost, "/api/v1/auth/login", "", "",
			map[string]string{"email": email, "password": password}, http.StatusOK)
		var decoded struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &decoded); err != nil || decoded.Token == "" {
			t.Fatalf("login failed: %v", err)
		}
		return id, decoded.Token
	}

	checkIdle(t)
	userA, tokenA := signIn("test_sa_a")
	userB, tokenB := signIn("test_sa_b")
	_, tokenEmpty := signIn("test_sa_empty")

	type fixture struct {
		uid       string
		token     string
		actID     string
		emptyAct  string
		label     string
		score     int
		prefSrc   string
		prefTime  time.Time
		rmssdVal  float64
		tsfelTag  string
		ctlVal    float64
		clusterID int
	}

	seedAccount := func(uid, token, label, prefSrc string, score int, prefTime time.Time, rmssd, ctl float64, clusterID int) fixture {
		t.Helper()
		actID := uuid.NewString()
		emptyAct := uuid.NewString()
		exec(t, `INSERT INTO activities (id, user_id, sport_type, started_at, title)
			VALUES ($1, $2, 'running', '2026-01-03T08:00:00Z', $3),
			       ($4, $2, 'running', '2026-01-02T08:00:00Z', 'Empty activity')`,
			actID, uid, "Synthetic "+label, emptyAct)

		prefISO := prefTime.UTC().Format(time.RFC3339Nano)
		expires := time.Now().UTC().Add(6 * time.Hour)
		computed := time.Now().UTC().Add(-15 * time.Minute)
		exec(t, `INSERT INTO user_readiness_preferences (user_id, preferred_source, updated_at)
			VALUES ($1, $2, $3)`, uid, prefSrc, prefTime)

		readinessJSON := `{"refused":false,"score":` + jsonInt(score) + `,"level":"good","factors":[],"missing_factors":[],"computed_at":"2026-01-03T07:00:00Z","data_window_end":null,"preferences_version":"` + prefISO + `","confidence":"high","recommendation_code":null,"signal_modifier":null,"degraded":null,"additive_marker":"` + label + `"}`
		anomaliesJSON := `[{"date":"2026-01-03","severity":"high","affected_metrics":["hrv_rmssd"],"details":[{"metric":"hrv_rmssd","value":` + jsonFloat(rmssd) + `,"zscore":-2.5,"baseline_mean":55.0,"baseline_std":5.0}]}]`
		projectionJSON := `{"slope":0.25,"current_ctl":` + jsonFloat(ctl) + `,"projected_ctl_28d":` + jsonFloat(ctl+7.0) + `,"trend":"building","trend_key":"building","data_points":30}`
		clustersJSON := `{"clusters":[{"id":` + jsonInt(clusterID) + `,"label":"` + label + `"}]}`
		correlationsJSON := `{"pairs":[{"metric":"` + label + `_corr","r":0.61}]}`
		changepointsJSON := `[{"date":"2026-01-01","direction":"up","tag":"` + label + `"}]`
		anomaliesV2JSON := `{"items":[{"tag":"` + label + `_anom_v2"}]}`
		correlationsV2JSON := `{"items":[{"tag":"` + label + `_corr_v2"}]}`

		for key, payload := range map[string]string{
			"readiness":              readinessJSON,
			"anomalies":              anomaliesJSON,
			"projection":             projectionJSON,
			"clusters":               clustersJSON,
			"correlations":           correlationsJSON,
			"changepoints.hrv_rmssd": changepointsJSON,
			"anomalies_v2":           anomaliesV2JSON,
			"correlations_v2":        correlationsV2JSON,
		} {
			exec(t, `INSERT INTO analytics_cache (user_id, cache_key, computed_at, expires_at, data)
				VALUES ($1, $2, $3, $4, $5::jsonb)`, uid, key, computed, expires, payload)
		}

		exec(t, `INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
			VALUES ($1, '2026-01-03', $2, 'hrv.rmssd', $3, NULL),
			       ($1, '2026-01-03', $2, 'hrv.empty_num', NULL, NULL),
			       ($1, '2026-01-03', $2, 'hrv.full_blob', NULL, $4::jsonb),
			       ($1, '2026-01-03', $2, 'tsfel.full_blob', NULL, $5::jsonb)`,
			uid, actID, rmssd, `{"owner":"`+label+`"}`, `{"tsfel_owner":"`+label+`"}`)

		return fixture{
			uid:       uid,
			token:     token,
			actID:     actID,
			emptyAct:  emptyAct,
			label:     label,
			score:     score,
			prefSrc:   prefSrc,
			prefTime:  prefTime,
			rmssdVal:  rmssd,
			tsfelTag:  label,
			ctlVal:    ctl,
			clusterID: clusterID,
		}
	}

	fixA := seedAccount(userA, tokenA, "alpha", "skadia", 74, time.Date(2026, 1, 3, 6, 0, 0, 0, time.UTC), 44.5, 52.0, 101)
	fixB := seedAccount(userB, tokenB, "beta", "manufacturer", 88, time.Date(2026, 1, 3, 6, 30, 0, 0, time.UTC), 66.5, 71.0, 202)

	// Cross-account contamination fixtures in user_daily_features:
	// 1. Foreign user_id attached to A's activity must NEVER be visible to A.
	exec(t, `INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
		VALUES ($1, '2026-01-03', $2, 'hrv.leaked', 999.0, NULL),
		       ($1, '2026-01-03', $2, 'tsfel.full_blob', NULL, '{"tsfel_owner":"leaked_foreign"}'::jsonb)`,
		userB, fixA.actID)
	// 2. Own user_id attached to B's activity must NEVER be accessible to A (404).
	exec(t, `INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
		VALUES ($1, '2026-01-03', $2, 'hrv.cross_act', 888.0, NULL),
		       ($1, '2026-01-03', $2, 'tsfel.full_blob', NULL, '{"tsfel_owner":"cross_activity"}'::jsonb)`,
		userA, fixB.actID)

	// A / B / A positive & isolation pass across all 11 GET endpoints.
	for _, tc := range []struct {
		own     fixture
		foreign fixture
	}{
		{fixA, fixB},
		{fixB, fixA},
		{fixA, fixB},
	} {
		// 1. insights/warnings
		res := request(t, http.MethodGet, "/api/v1/analytics/insights/warnings", tc.own.token, "", nil, http.StatusOK)
		var warnings []map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &warnings); err != nil || len(warnings) != 1 || warnings[0]["value"] != tc.own.rmssdVal {
			t.Fatalf("warnings for %s: %s (%v)", tc.own.label, res.Body.String(), err)
		}

		// 2. insights/projection
		res = request(t, http.MethodGet, "/api/v1/analytics/insights/projection", tc.own.token, "", nil, http.StatusOK)
		var projections []map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &projections); err != nil || len(projections) != 1 || projections[0]["current"] != tc.own.ctlVal {
			t.Fatalf("projection for %s: %s (%v)", tc.own.label, res.Body.String(), err)
		}

		// 3. insights/clusters
		res = request(t, http.MethodGet, "/api/v1/analytics/insights/clusters", tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), tc.own.label) || strings.Contains(res.Body.String(), tc.foreign.label) {
			t.Fatalf("clusters for %s: %s", tc.own.label, res.Body.String())
		}

		// 4. insights/correlations
		res = request(t, http.MethodGet, "/api/v1/analytics/insights/correlations", tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), tc.own.label+"_corr") {
			t.Fatalf("correlations for %s: %s", tc.own.label, res.Body.String())
		}

		// 5. changepoints
		res = request(t, http.MethodGet, "/api/v1/analytics/changepoints?metric=hrv_rmssd", tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), `"computed":true`) || !strings.Contains(res.Body.String(), tc.own.label) {
			t.Fatalf("changepoints for %s: %s", tc.own.label, res.Body.String())
		}
		request(t, http.MethodGet, "/api/v1/analytics/changepoints?metric=invalid", tc.own.token, "", nil, http.StatusBadRequest)

		// 6. anomalies-v2
		res = request(t, http.MethodGet, "/api/v1/analytics/anomalies-v2", tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), tc.own.label+"_anom_v2") {
			t.Fatalf("anomalies-v2 for %s: %s", tc.own.label, res.Body.String())
		}

		// 7. correlations-v2
		res = request(t, http.MethodGet, "/api/v1/analytics/correlations-v2", tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), tc.own.label+"_corr_v2") {
			t.Fatalf("correlations-v2 for %s: %s", tc.own.label, res.Body.String())
		}

		// 8. hrv-extended (own activity, empty own activity, foreign activity -> 404, missing -> 400, malformed -> 404)
		res = request(t, http.MethodGet, "/api/v1/analytics/hrv-extended?activity_id="+tc.own.actID, tc.own.token, "", nil, http.StatusOK)
		var hrvExt struct {
			ActivityID string          `json:"activity_id"`
			Features   map[string]any  `json:"features"`
			FullBlob   json.RawMessage `json:"full_blob"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &hrvExt); err != nil {
			t.Fatalf("decode hrv-extended: %v", err)
		}
		if hrvExt.ActivityID != tc.own.actID || hrvExt.Features["rmssd"] != tc.own.rmssdVal || len(hrvExt.Features) != 1 || !strings.Contains(string(hrvExt.FullBlob), tc.own.label) {
			t.Fatalf("unexpected hrv-extended for %s: %s", tc.own.label, res.Body.String())
		}
		if _, leaked := hrvExt.Features["leaked"]; leaked {
			t.Fatalf("foreign-assigned feature row leaked into hrv-extended: %s", res.Body.String())
		}
		res = request(t, http.MethodGet, "/api/v1/analytics/hrv-extended?activity_id="+tc.own.emptyAct, tc.own.token, "", nil, http.StatusOK)
		if strings.TrimSpace(res.Body.String()) != `{"activity_id":"`+tc.own.emptyAct+`","features":{},"full_blob":null}` {
			t.Fatalf("empty hrv-extended shape changed: %s", res.Body.String())
		}
		request(t, http.MethodGet, "/api/v1/analytics/hrv-extended", tc.own.token, "", nil, http.StatusBadRequest)
		request(t, http.MethodGet, "/api/v1/analytics/hrv-extended?activity_id="+tc.foreign.actID, tc.own.token, "", nil, http.StatusNotFound)
		request(t, http.MethodGet, "/api/v1/analytics/hrv-extended?activity_id="+uuid.NewString(), tc.own.token, "", nil, http.StatusNotFound)
		request(t, http.MethodGet, "/api/v1/analytics/hrv-extended?activity_id=not-a-uuid", tc.own.token, "", nil, http.StatusNotFound)

		// 9. features (TSFEL)
		res = request(t, http.MethodGet, "/api/v1/analytics/features?activity_id="+tc.own.actID, tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), `"computed":true`) || !strings.Contains(res.Body.String(), tc.own.tsfelTag) || strings.Contains(res.Body.String(), "leaked_foreign") {
			t.Fatalf("unexpected features for %s: %s", tc.own.label, res.Body.String())
		}
		res = request(t, http.MethodGet, "/api/v1/analytics/features?activity_id="+tc.own.emptyAct, tc.own.token, "", nil, http.StatusOK)
		if !strings.Contains(res.Body.String(), `"computed":false`) {
			t.Fatalf("empty features for %s: %s", tc.own.label, res.Body.String())
		}
		request(t, http.MethodGet, "/api/v1/analytics/features", tc.own.token, "", nil, http.StatusBadRequest)
		request(t, http.MethodGet, "/api/v1/analytics/features?activity_id="+tc.foreign.actID, tc.own.token, "", nil, http.StatusNotFound)
		request(t, http.MethodGet, "/api/v1/analytics/features?activity_id=not-a-uuid", tc.own.token, "", nil, http.StatusNotFound)

		// 10. readiness
		res = request(t, http.MethodGet, "/api/v1/analytics/readiness", tc.own.token, "", nil, http.StatusOK)
		var readiness map[string]any
		if err := json.Unmarshal(res.Body.Bytes(), &readiness); err != nil {
			t.Fatalf("decode readiness: %v", err)
		}
		if int(readiness["score"].(float64)) != tc.own.score || readiness["additive_marker"] != tc.own.label || readiness["degraded"] != nil {
			t.Fatalf("unexpected readiness for %s: %s", tc.own.label, res.Body.String())
		}

		// 11. user/readiness-preferences
		res = request(t, http.MethodGet, "/api/v1/user/readiness-preferences", tc.own.token, "", nil, http.StatusOK)
		var prefResp struct {
			PreferredSource *string `json:"preferred_source"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &prefResp); err != nil || prefResp.PreferredSource == nil || *prefResp.PreferredSource != tc.own.prefSrc {
			t.Fatalf("unexpected preference for %s: %s (%v)", tc.own.label, res.Body.String(), err)
		}
	}

	// Empty account: 204 for cache endpoints, computed=false for changepoints,
	// refused service_unavailable for readiness, preferred_source=null for preferences.
	for _, p := range []string{
		"/api/v1/analytics/insights/warnings",
		"/api/v1/analytics/insights/projection",
		"/api/v1/analytics/insights/clusters",
		"/api/v1/analytics/insights/correlations",
		"/api/v1/analytics/anomalies-v2",
		"/api/v1/analytics/correlations-v2",
	} {
		request(t, http.MethodGet, p, tokenEmpty, "", nil, http.StatusNoContent)
	}
	res := request(t, http.MethodGet, "/api/v1/analytics/changepoints?metric=resting_hr", tokenEmpty, "", nil, http.StatusOK)
	if !strings.Contains(res.Body.String(), `"computed":false`) {
		t.Fatalf("empty changepoints: %s", res.Body.String())
	}
	res = request(t, http.MethodGet, "/api/v1/analytics/readiness", tokenEmpty, "", nil, http.StatusOK)
	if !strings.Contains(res.Body.String(), `"refused":true`) || !strings.Contains(res.Body.String(), `"service_unavailable"`) {
		t.Fatalf("empty readiness: %s", res.Body.String())
	}
	res = request(t, http.MethodGet, "/api/v1/user/readiness-preferences", tokenEmpty, "", nil, http.StatusOK)
	if strings.TrimSpace(res.Body.String()) != `{"preferred_source":null}` {
		t.Fatalf("empty preference: %s", res.Body.String())
	}

	// PUT readiness-preferences stays on writer path; verify its readback stays
	// compatible with the bound GET using an owner-backed writer handler.
	ownerH := &handler.Handler{DB: ownerDB, Settings: st, AnalyticsInvalidator: fakeInv}
	putRouter := buildRouter(cfg, ownerDB, st, rl, login, ownerH, analyticsH, t.Context())
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/user/readiness-preferences", strings.NewReader(`{"preferred_source":"manufacturer"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putReq.Header.Set("Authorization", "Bearer "+tokenA)
	putRec := httptest.NewRecorder()
	putRouter.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK || strings.TrimSpace(putRec.Body.String()) != `{"preferred_source":"manufacturer"}` {
		t.Fatalf("PUT readiness-preferences readback failed: %d %s", putRec.Code, putRec.Body.String())
	}
	res = request(t, http.MethodGet, "/api/v1/user/readiness-preferences", tokenA, "", nil, http.StatusOK)
	if strings.TrimSpace(res.Body.String()) != `{"preferred_source":"manufacturer"}` {
		t.Fatalf("bound GET after PUT: %s", res.Body.String())
	}
	// After A's preference changed, A's readiness becomes degraded while B's stays fresh.
	res = request(t, http.MethodGet, "/api/v1/analytics/readiness", tokenA, "", nil, http.StatusOK)
	var readinessA map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &readinessA); err != nil || readinessA["degraded"] != "service_unavailable" {
		t.Fatalf("readiness for A after pref change must be degraded: %s (%v)", res.Body.String(), err)
	}
	res = request(t, http.MethodGet, "/api/v1/analytics/readiness", tokenB, "", nil, http.StatusOK)
	var readinessB map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &readinessB); err != nil || readinessB["degraded"] != nil {
		t.Fatalf("A's pref change must not affect B's readiness: %s (%v)", res.Body.String(), err)
	}

	// Unauthenticated -> 401 on all 11 routes.
	activitiesScoped := []string{
		"/api/v1/analytics/insights/warnings",
		"/api/v1/analytics/insights/projection",
		"/api/v1/analytics/insights/clusters",
		"/api/v1/analytics/insights/correlations",
		"/api/v1/analytics/changepoints?metric=hrv_rmssd",
		"/api/v1/analytics/features?activity_id=" + fixA.actID,
		"/api/v1/analytics/anomalies-v2",
		"/api/v1/analytics/correlations-v2",
	}
	healthScoped := []string{
		"/api/v1/analytics/hrv-extended?activity_id=" + fixA.actID,
		"/api/v1/analytics/readiness",
		"/api/v1/user/readiness-preferences",
	}
	for _, p := range append(append([]string(nil), activitiesScoped...), healthScoped...) {
		request(t, http.MethodGet, p, "", "", nil, http.StatusUnauthorized)
	}

	// API key scope enforcement must remain unchanged.
	issueKey := func(scope string) string {
		t.Helper()
		r := request(t, http.MethodPost, "/api/v1/auth/api-keys", tokenA, "",
			map[string]any{"name": "Synthetic " + scope, "scopes": []string{scope}}, http.StatusCreated)
		var out struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || out.Key == "" {
			t.Fatalf("issue api key %s: %v", scope, err)
		}
		return out.Key
	}
	actKey := issueKey(middleware.ScopeActivitiesRead)
	healthKey := issueKey(middleware.ScopeHealthRead)

	for _, p := range activitiesScoped {
		request(t, http.MethodGet, p, "", actKey, nil, http.StatusOK)
		denied := request(t, http.MethodGet, p, "", healthKey, nil, http.StatusForbidden)
		if !strings.Contains(denied.Body.String(), `"insufficient_scope"`) || !strings.Contains(denied.Body.String(), middleware.ScopeActivitiesRead) {
			t.Fatalf("expected insufficient_scope (%s) for health key on %s: %s", middleware.ScopeActivitiesRead, p, denied.Body.String())
		}
	}
	for _, p := range healthScoped {
		request(t, http.MethodGet, p, "", healthKey, nil, http.StatusOK)
		denied := request(t, http.MethodGet, p, "", actKey, nil, http.StatusForbidden)
		if !strings.Contains(denied.Body.String(), `"insufficient_scope"`) || !strings.Contains(denied.Body.String(), middleware.ScopeHealthRead) {
			t.Fatalf("expected insufficient_scope (%s) for activities key on %s: %s", middleware.ScopeHealthRead, p, denied.Body.String())
		}
	}
}

func jsonInt(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func jsonFloat(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestStoredAnalyticsRevokedColumnPrivilegeReturns500 verifies against a real
// PostgreSQL 42501 privilege error on each of the three tables that none of the
// eleven GET endpoints masks a revoked column grant as 204, 404, empty or fresh.
func TestStoredAnalyticsRevokedColumnPrivilegeReturns500(t *testing.T) {
	ctx := t.Context()
	admin := testdb.Open(t)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	dbName := "skadia_test_" + hex.EncodeToString(suffix[:])
	dbIdent := pgx.Identifier{dbName}.Sanitize()
	reqRole := dbrole.ForDatabase(dbrole.Request, dbName)
	reqIdent := pgx.Identifier{reqRole}.Sanitize()

	if _, err := admin.Exec(ctx, "CREATE DATABASE "+dbIdent); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP DATABASE "+dbIdent); err != nil {
			t.Errorf("drop synthetic privilege database: %v", err)
		}
		if _, err := admin.Exec(cleanup, "DROP ROLE IF EXISTS "+reqIdent); err != nil {
			t.Errorf("drop synthetic request role: %v", err)
		}
	})

	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = dbName
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	uid := uuid.NewString()
	actID := uuid.NewString()
	prefTime := time.Date(2026, 2, 10, 9, 0, 0, 0, time.UTC)
	prefISO := prefTime.Format(time.RFC3339Nano)
	setup := fmt.Sprintf(`
		CREATE ROLE %[1]s NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
		GRANT USAGE ON SCHEMA public TO %[1]s;
		CREATE TABLE public.users (id uuid PRIMARY KEY);
		CREATE TABLE public.activities (id uuid PRIMARY KEY, user_id uuid NOT NULL REFERENCES public.users(id));
		CREATE TABLE public.analytics_cache (
			user_id uuid NOT NULL REFERENCES public.users(id),
			cache_key text NOT NULL,
			computed_at timestamptz NOT NULL DEFAULT now(),
			expires_at timestamptz,
			data jsonb NOT NULL,
			PRIMARY KEY (user_id, cache_key)
		);
		CREATE TABLE public.user_daily_features (
			user_id uuid NOT NULL,
			date date NOT NULL,
			activity_id uuid NOT NULL,
			feature_key text NOT NULL,
			value_num double precision,
			value_json jsonb,
			computed_at timestamptz DEFAULT now(),
			PRIMARY KEY (user_id, date, feature_key, activity_id)
		);
		CREATE TABLE public.user_readiness_preferences (
			user_id uuid PRIMARY KEY REFERENCES public.users(id),
			preferred_source text,
			updated_at timestamptz NOT NULL DEFAULT now()
		);
		ALTER TABLE public.activities ENABLE ROW LEVEL SECURITY;
		ALTER TABLE public.analytics_cache ENABLE ROW LEVEL SECURITY;
		ALTER TABLE public.user_daily_features ENABLE ROW LEVEL SECURITY;
		ALTER TABLE public.user_readiness_preferences ENABLE ROW LEVEL SECURITY;
		CREATE POLICY request_account ON public.activities FOR SELECT TO %[1]s
			USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
		CREATE POLICY request_stored_analytics_account ON public.analytics_cache AS RESTRICTIVE FOR SELECT TO %[1]s
			USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
		CREATE POLICY request_stored_analytics_read ON public.analytics_cache FOR SELECT TO %[1]s
			USING (true);
		CREATE POLICY request_stored_analytics_account ON public.user_daily_features AS RESTRICTIVE FOR SELECT TO %[1]s
			USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
		CREATE POLICY request_stored_analytics_read ON public.user_daily_features FOR SELECT TO %[1]s
			USING (true);
		CREATE POLICY request_stored_analytics_account ON public.user_readiness_preferences AS RESTRICTIVE FOR SELECT TO %[1]s
			USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
		CREATE POLICY request_stored_analytics_read ON public.user_readiness_preferences FOR SELECT TO %[1]s
			USING (true);
		GRANT SELECT (id, user_id) ON public.activities TO %[1]s;
		GRANT SELECT (user_id, cache_key, computed_at, expires_at, data) ON public.analytics_cache TO %[1]s;
		GRANT SELECT (user_id, activity_id, feature_key, value_num, value_json) ON public.user_daily_features TO %[1]s;
		GRANT SELECT (user_id, preferred_source, updated_at) ON public.user_readiness_preferences TO %[1]s;
	`, reqIdent)
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.users (id) VALUES ($1)`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.activities (id, user_id) VALUES ($1, $2)`, actID, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.user_readiness_preferences (user_id, preferred_source, updated_at) VALUES ($1, 'skadia', $2)`, uid, prefTime); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().Add(4 * time.Hour)
	for key, payload := range map[string]string{
		"readiness":              `{"refused":false,"score":80,"level":"optimal","factors":[],"missing_factors":[],"computed_at":"2026-02-10T09:05:00Z","data_window_end":null,"preferences_version":"` + prefISO + `","confidence":"high","recommendation_code":null,"signal_modifier":null,"degraded":null}`,
		"anomalies":              `[{"date":"2026-02-10","severity":"medium","affected_metrics":["hrv_rmssd"],"details":[{"metric":"hrv_rmssd","value":45,"zscore":-2.1,"baseline_mean":55,"baseline_std":5}]}]`,
		"projection":             `{"slope":0.2,"current_ctl":50,"projected_ctl_28d":55,"trend":"building","trend_key":"building","data_points":20}`,
		"clusters":               `{"clusters":[{"id":1}]}`,
		"correlations":           `{"pairs":[]}`,
		"changepoints.hrv_rmssd": `[{"date":"2026-02-01"}]`,
		"anomalies_v2":           `{"items":[]}`,
		"correlations_v2":        `{"items":[]}`,
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO public.analytics_cache (user_id, cache_key, computed_at, expires_at, data) VALUES ($1, $2, now(), $3, $4::jsonb)`, uid, key, expires, payload); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
		VALUES ($1, '2026-02-10', $2, 'hrv.rmssd', 47.0, NULL),
		       ($1, '2026-02-10', $2, 'tsfel.full_blob', NULL, '{"f":1}'::jsonb)`, uid, actID); err != nil {
		t.Fatal(err)
	}

	db := &database.DB{Pool: pool}
	h := &handler.Handler{DB: db}
	ah := analyticshandler.NewHandler(db, &event.FakeInvalidator{})

	type endpoint struct {
		name string
		fn   http.HandlerFunc
		path string
	}
	cacheEndpoints := []endpoint{
		{"warnings", ah.GetInsightsWarnings, "/api/v1/analytics/insights/warnings"},
		{"projection", ah.GetInsightsProjection, "/api/v1/analytics/insights/projection"},
		{"clusters", ah.GetInsightsClusters, "/api/v1/analytics/insights/clusters"},
		{"correlations", ah.GetInsightsCorrelations, "/api/v1/analytics/insights/correlations"},
		{"changepoints", ah.GetChangepoints, "/api/v1/analytics/changepoints?metric=hrv_rmssd"},
		{"anomalies-v2", ah.GetAnomaliesV2, "/api/v1/analytics/anomalies-v2"},
		{"correlations-v2", ah.GetCorrelationsV2, "/api/v1/analytics/correlations-v2"},
	}
	featureEndpoints := []endpoint{
		{"hrv-extended", ah.GetHRVExtended, "/api/v1/analytics/hrv-extended?activity_id=" + actID},
		{"features", ah.GetActivityFeatures, "/api/v1/analytics/features?activity_id=" + actID},
	}
	readinessEp := endpoint{"readiness", ah.GetReadiness, "/api/v1/analytics/readiness"}
	prefEp := endpoint{"readiness-preferences", h.GetUserReadinessPreferences, "/api/v1/user/readiness-preferences"}

	call := func(ep endpoint, wantStatus int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, ep.path, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
		rec := httptest.NewRecorder()
		ep.fn(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s: HTTP %d, want %d; body=%s", ep.name, rec.Code, wantStatus, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Baseline: all 11 endpoints return 200 with intact column grants.
	for _, ep := range append(append(append([]endpoint(nil), cacheEndpoints...), featureEndpoints...), readinessEp, prefEp) {
		call(ep, http.StatusOK)
	}

	// 1. Revoke analytics_cache.data -> all 7 cache GETs and readiness return 500.
	if _, err := pool.Exec(ctx, "REVOKE SELECT (data) ON public.analytics_cache FROM "+reqIdent); err != nil {
		t.Fatal(err)
	}
	for _, ep := range cacheEndpoints {
		call(ep, http.StatusInternalServerError)
	}
	if body := call(readinessEp, http.StatusInternalServerError); !strings.Contains(body, "readiness read failed") {
		t.Fatalf("readiness 500 body = %s, want neutral readiness read failed", body)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT (data) ON public.analytics_cache TO "+reqIdent); err != nil {
		t.Fatal(err)
	}

	// 2. Revoke user_daily_features.value_json -> both feature GETs return 500.
	if _, err := pool.Exec(ctx, "REVOKE SELECT (value_json) ON public.user_daily_features FROM "+reqIdent); err != nil {
		t.Fatal(err)
	}
	for _, ep := range featureEndpoints {
		call(ep, http.StatusInternalServerError)
	}
	if _, err := pool.Exec(ctx, "GRANT SELECT (value_json) ON public.user_daily_features TO "+reqIdent); err != nil {
		t.Fatal(err)
	}

	// 3. Revoke user_readiness_preferences.preferred_source -> preference GET and readiness return 500,
	// and GetReadinessSnapshot propagates the underlying 42501 error directly (not ErrTxCommitRollback).
	if _, err := pool.Exec(ctx, "REVOKE SELECT (preferred_source) ON public.user_readiness_preferences FROM "+reqIdent); err != nil {
		t.Fatal(err)
	}
	if _, snapErr := db.GetReadinessSnapshot(ctx, uid); snapErr == nil {
		t.Fatal("GetReadinessSnapshot succeeded despite revoked preference column privilege")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(snapErr, &pgErr) || pgErr.Code != "42501" || errors.Is(snapErr, pgx.ErrTxCommitRollback) {
			t.Fatalf("GetReadinessSnapshot err = %v, want direct SQLSTATE 42501 (not ErrTxCommitRollback)", snapErr)
		}
	}
	call(prefEp, http.StatusInternalServerError)
	if body := call(readinessEp, http.StatusInternalServerError); !strings.Contains(body, "readiness read failed") {
		t.Fatalf("readiness preference-error 500 body = %s, want neutral readiness read failed", body)
	}
}
