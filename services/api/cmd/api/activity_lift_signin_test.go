package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestActivityLiftReadsAfterWebSignIn(t *testing.T) {
	pool := testdb.Open(t)
	const password = "synthetic lift account integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	a := seedActivityChildrenSignIn(t, pool, hash, "A", "auto_first")
	b := seedActivityChildrenSignIn(t, pool, hash, "B", "source_first")
	for _, f := range []activityChildrenSignInFixture{a, b} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO activity_lift_candidates(activity_id,started_at,ended_at,duration_s,ascent_m,confidence,source)
            VALUES($1,'2026-01-02T03:05:00Z','2026-01-02T03:08:00Z',180,120,'high','heuristic')`, f.child); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(t.Context(), `UPDATE user_enrichment_settings SET enable_lift_detection=false WHERE user_id=$1`, b.account); err != nil {
		t.Fatal(err)
	}
	restricted, idle := activityChildrenReadonlyStart(t, pool)
	router := activityChildrenSignInRouter(t, &database.DB{Pool: pool}, &database.DB{Pool: restricted})
	tokens := []string{activityChildrenSignIn(t, router, a.email, password), activityChildrenSignIn(t, router, b.email, password)}
	get := func(token, id, suffix string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+suffix, nil).WithContext(t.Context())
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		idle()
		return response
	}
	for i, f := range []activityChildrenSignInFixture{a, b} {
		first := get(tokens[i], f.child, "/lifts/candidates")
		alias := get(tokens[i], f.child, "/lift-candidates")
		var rows []database.LiftCandidate
		if first.Code != 200 || alias.Code != 200 || first.Body.String() != alias.Body.String() || json.Unmarshal(first.Body.Bytes(), &rows) != nil || len(rows) != 1 || rows[0].ActivityID != f.child {
			t.Fatal("own candidate aliases differ after web login")
		}
		response := get(tokens[i], f.child, "/lifts/detection-config")
		var config struct {
			Master    bool `json:"master_enabled"`
			Effective struct {
				OSM       bool `json:"osm"`
				Heuristic bool `json:"heuristic"`
			} `json:"effective"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &config) != nil || config.Master != (i == 0) || config.Effective.Heuristic != (i == 0) || config.Effective.OSM {
			t.Fatal("account configuration was not preserved")
		}
		foreign := b.child
		if i == 1 {
			foreign = a.child
		}
		for _, id := range []string{foreign, uuid.NewString()} {
			for _, suffix := range []string{"/lifts/candidates", "/lift-candidates", "/lifts/detection-config"} {
				if response := get(tokens[i], id, suffix); response.Code != 404 {
					t.Fatalf("foreign or unknown read: HTTP %d", response.Code)
				}
			}
		}
		if response := get(tokens[i], f.parent, "/lifts/candidates"); response.Code != 200 || response.Body.String() != "[]\n" {
			t.Fatal("empty candidates must be a JSON array")
		}
	}
	for _, suffix := range []string{"/lifts/candidates", "/lift-candidates", "/lifts/detection-config"} {
		if response := get("", a.child, suffix); response.Code != 401 {
			t.Fatalf("anonymous read: HTTP %d", response.Code)
		}
	}
}

// All three routes retain their existing session-only API-key policy.
func TestActivityLiftReadsRejectAPIKeys(t *testing.T) {
	pool := testdb.Open(t)
	f := seedActivityChildrenSignIn(t, pool, "unused password hash", "key", "auto_first")
	token, err := auth.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	key := "ska_" + token
	hash := sha256.Sum256([]byte(key))
	if _, err := pool.Exec(t.Context(), `INSERT INTO user_api_keys(user_id,name,key_prefix,key_hash,scopes)
        VALUES($1,'Synthetic lift key',$2,$3,$4)`, f.account, key[:12], hex.EncodeToString(hash[:]), middleware.AllUserScopes); err != nil {
		t.Fatal(err)
	}
	router := buildLiveTestRouter(t, &database.DB{Pool: pool})
	for _, suffix := range []string{"/lifts/candidates", "/lift-candidates", "/lifts/detection-config"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+f.child+suffix, nil).WithContext(t.Context())
		req.Header.Set("Authorization", "Bearer "+key)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		var body struct {
			Error string `json:"error"`
		}
		if response.Code != http.StatusForbidden || json.Unmarshal(response.Body.Bytes(), &body) != nil || body.Error != "scope_not_allowed" {
			t.Fatalf("lift read API-key policy: HTTP %d", response.Code)
		}
	}
}
