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

func TestOwnRoutesAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	pool, checkIdle := accountProfileReadTestPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"app.url": cfg.AppURL, "auth.api_keys_enabled": "true"})
	rl := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	// Sign-in and key checks use the normal pool. The route handlers get a
	// single connection that idles as the reader role: it has no rule for
	// route photos and no bound account, so they must use their own
	// account-bound transactions.
	h := &handler.Handler{DB: &database.DB{Pool: pool}, Settings: st}
	router := buildRouter(cfg, db, st, rl, login, h, analyticshandler.NewHandler(db, nil), t.Context())

	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	request := func(t *testing.T, method, path, token, key string, payload any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var body []byte
		if payload != nil {
			var err error
			if body, err = json.Marshal(payload); err != nil {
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
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, res.Code, status, res.Body)
		}
		if method == http.MethodGet {
			checkIdle(t)
		}
		return res
	}
	const password = "synthetic route integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	signIn := func() (string, string) {
		t.Helper()
		id := uuid.NewString()
		username := "test_routes_" + id[:8]
		email := username + "@example.test"
		exec(t, `INSERT INTO users (id,username,email,password_hash,registration_source,email_verified,is_active)
			VALUES ($1,$2,$3,$4,'test',true,true)`, id, username, email, hash)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, sql := range []string{`DELETE FROM planned_routes WHERE user_id=$1`, `DELETE FROM users WHERE id=$1`} {
				if _, err := db.Pool.Exec(ctx, sql, id); err != nil {
					t.Errorf("delete synthetic account data: %v", err)
				}
			}
		})
		res := request(t, http.MethodPost, "/api/v1/auth/login", "", "", map[string]string{"email": email, "password": password}, http.StatusOK)
		var decoded struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &decoded); err != nil || decoded.Token == "" {
			t.Fatalf("login did not return a session: %v", err)
		}
		return id, decoded.Token
	}
	checkIdle(t)
	a, tokenA := signIn()
	b, tokenB := signIn()
	_, tokenEmpty := signIn()

	seed := func(user, name string) (string, string) {
		t.Helper()
		older, newer := uuid.NewString(), uuid.NewString()
		exec(t, `INSERT INTO planned_routes (id,user_id,name,sport_type,sub_type,geometry,waypoints,segments,total_distance_m,updated_at,source_id)
			VALUES ($1,$3,$4 || ' older','cycling','mountain',ST_GeomFromText('LINESTRING(10.01 47.01,10.02 47.02)',4326),
				'[{"id":"w1","latlng":[47.01,10.01],"type":"start","poi_name":"Synthetic spring"}]','[]',1200,'2026-01-01T08:00:00Z','synthetic-source'),
			($2,$3,$4 || ' newer','hiking',NULL,ST_GeomFromText('LINESTRING(10.03 47.03,10.04 47.04)',4326),'[]','[]',3400,'2026-01-02T08:00:00Z',NULL)`,
			older, newer, user, name)
		exec(t, `INSERT INTO route_photos (route_id,user_id,file_hash,original_name,sort_order) VALUES ($1,$2,'synthetic-hash','summit.jpg',0)`, older, user)
		return older, newer
	}
	olderA, newerA := seed(a, "Account one")
	olderB, newerB := seed(b, "Account two")

	type listBody struct {
		Routes []model.PlannedRoute `json:"routes"`
		Total  int                  `json:"total"`
		Limit  int                  `json:"limit"`
		Offset int                  `json:"offset"`
	}
	for _, tc := range []struct{ token, user, older, newer, name string }{
		{tokenA, a, olderA, newerA, "Account one"}, {tokenB, b, olderB, newerB, "Account two"}, {tokenA, a, olderA, newerA, "Account one"},
	} {
		res := request(t, http.MethodGet, "/api/v1/routes", tc.token, "", nil, http.StatusOK)
		var list listBody
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || list.Total != 2 || list.Limit != 50 || list.Offset != 0 ||
			len(list.Routes) != 2 || list.Routes[0].ID != tc.newer || list.Routes[1].ID != tc.older ||
			list.Routes[0].UserID != tc.user || list.Routes[1].Name != tc.name+" older" || list.Routes[1].GeometryGeoJSON == "" {
			t.Fatalf("unexpected list: %s (%v)", res.Body, err)
		}
		res = request(t, http.MethodGet, "/api/v1/routes?limit=1&offset=1&sort=distance&sport_type=cycling&sub_type=mountain&search=OLDER", tc.token, "", nil, http.StatusOK)
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || list.Total != 1 || list.Limit != 1 || list.Offset != 1 || len(list.Routes) != 0 ||
			!strings.Contains(res.Body.String(), `"routes":[]`) {
			t.Fatalf("unexpected filtered page: %s (%v)", res.Body, err)
		}
		res = request(t, http.MethodGet, "/api/v1/routes/"+tc.older, tc.token, "", nil, http.StatusOK)
		var route model.PlannedRoute
		if err := json.Unmarshal(res.Body.Bytes(), &route); err != nil || route.ID != tc.older || route.UserID != tc.user ||
			len(route.Waypoints) != 1 || len(route.Photos) != 1 || route.Photos[0].RouteID != tc.older ||
			route.Photos[0].ThumbURL != "/routes/"+tc.older+"/photos/"+route.Photos[0].ID+"/thumb" ||
			res.Header().Get("ETag") != `"1"` || strings.Contains(res.Body.String(), "synthetic-source") {
			t.Fatalf("unexpected detail: %s (%v)", res.Body, err)
		}
		res = request(t, http.MethodGet, "/api/v1/routes/"+tc.older+"/gpx", tc.token, "", nil, http.StatusOK)
		if got := res.Header().Get("Content-Type"); got != "application/gpx+xml; charset=utf-8" ||
			!strings.Contains(res.Header().Get("Content-Disposition"), "older.gpx") ||
			!strings.Contains(res.Body.String(), "<name>"+tc.name+" older</name>") ||
			!strings.Contains(res.Body.String(), "<name>Synthetic spring</name>") ||
			!strings.Contains(res.Body.String(), `<trkpt lat="47.0100000" lon="10.0100000"/>`) {
			t.Fatalf("unexpected GPX (%s): %s", got, res.Body)
		}
	}

	res := request(t, http.MethodGet, "/api/v1/routes", tokenEmpty, "", nil, http.StatusOK)
	if strings.TrimSpace(res.Body.String()) != `{"limit":50,"offset":0,"routes":[],"total":0}` {
		t.Fatalf("empty list: %s", res.Body)
	}

	missing := uuid.NewString()
	for _, tc := range []struct {
		path, token string
		status      int
	}{
		{"/api/v1/routes", "", http.StatusUnauthorized},
		{"/api/v1/routes/" + olderA, "", http.StatusUnauthorized},
		{"/api/v1/routes/" + olderA + "/gpx", "", http.StatusUnauthorized},
		{"/api/v1/routes/" + olderB, tokenA, http.StatusNotFound},
		{"/api/v1/routes/" + olderB + "/gpx", tokenA, http.StatusNotFound},
		{"/api/v1/routes/" + olderA, tokenB, http.StatusNotFound},
		{"/api/v1/routes/" + newerA + "/gpx", tokenEmpty, http.StatusNotFound},
		{"/api/v1/routes/" + missing, tokenA, http.StatusNotFound},
		{"/api/v1/routes/" + missing + "/gpx", tokenA, http.StatusNotFound},
		{"/api/v1/routes/not-a-uuid", tokenA, http.StatusInternalServerError},
		{"/api/v1/routes/not-a-uuid/gpx", tokenA, http.StatusInternalServerError},
	} {
		res := request(t, http.MethodGet, tc.path, tc.token, "", nil, tc.status)
		if tc.status == http.StatusUnauthorized {
			continue
		}
		// A foreign route answers exactly like one that does not exist.
		want := "route not found"
		if tc.status == http.StatusInternalServerError {
			want = "database error"
		}
		var p model.ProblemDetail
		if err := json.Unmarshal(res.Body.Bytes(), &p); err != nil || p.Detail != want || strings.Contains(res.Body.String(), "Account") {
			t.Fatalf("unexpected error: %s (%v)", res.Body, err)
		}
	}

	issue := func(scope string) string {
		t.Helper()
		issued := request(t, http.MethodPost, "/api/v1/auth/api-keys", tokenA, "", map[string]any{"name": "Synthetic " + scope, "scopes": []string{scope}}, http.StatusCreated)
		var key struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(issued.Body.Bytes(), &key); err != nil || key.Key == "" {
			t.Fatalf("issue key: %v", err)
		}
		return key.Key
	}
	request(t, http.MethodPost, "/api/v1/routes/gpx", "", "", nil, http.StatusUnauthorized)
	request(t, http.MethodPost, "/api/v1/routes/gpx", "", issue(middleware.ScopeRoutesWrite), nil, http.StatusForbidden)
	request(t, http.MethodPost, "/api/v1/routes/gpx", tokenA, "", nil, http.StatusBadRequest)
	routesKey, otherKey := issue(middleware.ScopeRoutesRead), issue(middleware.ScopeActivitiesRead)
	var list listBody
	res = request(t, http.MethodGet, "/api/v1/routes?sort=name", "", routesKey, nil, http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || list.Total != 2 || len(list.Routes) != 2 || list.Routes[0].ID != newerA || list.Routes[1].ID != olderA {
		t.Fatalf("unexpected key list: %s (%v)", res.Body, err)
	}
	request(t, http.MethodGet, "/api/v1/routes/"+olderA, "", routesKey, nil, http.StatusOK)
	request(t, http.MethodGet, "/api/v1/routes/"+olderA+"/gpx", "", routesKey, nil, http.StatusOK)
	request(t, http.MethodGet, "/api/v1/routes/"+olderB, "", routesKey, nil, http.StatusNotFound)
	request(t, http.MethodGet, "/api/v1/routes/"+olderB+"/gpx", "", routesKey, nil, http.StatusNotFound)
	for _, path := range []string{"/api/v1/routes", "/api/v1/routes/" + olderA, "/api/v1/routes/" + olderA + "/gpx"} {
		denied := request(t, http.MethodGet, path, "", otherKey, nil, http.StatusForbidden)
		if !strings.Contains(denied.Body.String(), "insufficient_scope") {
			t.Fatalf("key without the routes scope must stay denied: %s", denied.Body)
		}
	}
}
