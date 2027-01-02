package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// accessServer is the whole router on a database in one of the account modes.
type accessServer struct {
	t       *testing.T
	db      *database.DB
	router  http.Handler
	fixture *pgxpool.Pool
}

type accessUser struct{ id, token string }

type externalAccess struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	ReadScopes  []string   `json:"read_scopes"`
	WriteScopes []string   `json:"write_scopes"`
	Version     string     `json:"version"`
	Status      string     `json:"status"`
	KeyPrefix   string     `json:"key_prefix"`
	ExpiresAt   *time.Time `json:"expires_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
}

type issuedAccess struct {
	Access externalAccess `json:"access"`
	Key    string         `json:"key"`
}

func inBothAccountModes(t *testing.T, test func(*testing.T, *accessServer)) {
	for _, mode := range []string{"off", "strict"} {
		t.Run(mode, func(t *testing.T) {
			db := &database.DB{Pool: testdb.Open(t)}
			if mode == "strict" {
				db.Pool, db.Accounts = strict.Open(t)
			}
			test(t, &accessServer{t: t, db: db, router: buildLiveTestRouter(t, db), fixture: testdb.Open(t)})
		})
	}
}

func (s *accessServer) exec(sql string, args ...any) {
	s.t.Helper()
	if _, err := s.fixture.Exec(s.t.Context(), sql, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *accessServer) count(sql string, args ...any) (n int) {
	s.t.Helper()
	if err := s.fixture.QueryRow(s.t.Context(), sql, args...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *accessServer) user(admin bool) accessUser {
	s.t.Helper()
	id := uuid.NewString()
	s.exec(`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active)
		VALUES ($1, $2, $3, true, 'test', $4, true)`, id, "access_"+id[:8], "access_"+id[:8]+"@example.test", admin)
	testdb.CleanupAccountsWithoutStreams(s.t, s.fixture, id)
	token, err := auth.IssueJWT(id, admin, true, false, 0, []byte(strings.Repeat("a", 32)))
	if err != nil {
		s.t.Fatal(err)
	}
	return accessUser{id, token}
}

func (s *accessServer) send(credential, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+credential)
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	return w
}

// want sends a request and checks its status and, if given, its error code.
func (s *accessServer) want(status int, code, credential, method, path, body string) []byte {
	s.t.Helper()
	w := s.send(credential, method, path, body)
	var problem struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &problem)
	if w.Code != status || problem.Code != code {
		s.t.Fatalf("%s %s %s: %d %q, want %d %q: %s", method, path, body, w.Code, problem.Code, status, code, w.Body)
	}
	return w.Body.Bytes()
}

func (s *accessServer) issue(user accessUser, path, body string) issuedAccess {
	s.t.Helper()
	var issued issuedAccess
	if err := json.Unmarshal(s.want(http.StatusCreated, "", user.token, http.MethodPost, path, body), &issued); err != nil {
		s.t.Fatal(err)
	}
	return issued
}

func (s *accessServer) list(user accessUser) []externalAccess {
	s.t.Helper()
	var list struct {
		Accesses       []externalAccess `json:"accesses"`
		MaxAccesses    int              `json:"max_accesses"`
		APIKeysEnabled bool             `json:"api_keys_enabled"`
	}
	raw := s.want(http.StatusOK, "", user.token, http.MethodGet, "/agent/accesses", "")
	if err := json.Unmarshal(raw, &list); err != nil || list.Accesses == nil || list.MaxAccesses != 10 || !list.APIKeysEnabled {
		s.t.Fatalf("list = %s, %v", raw, err)
	}
	return list.Accesses
}

// valid reports whether the sign-in still accepts a key. An access key opens one
// route only, so the refusal elsewhere shows whether it was known.
func (s *accessServer) valid(key string) bool {
	s.t.Helper()
	w := s.send(key, http.MethodGet, "/gear", "")
	switch {
	case w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "insufficient_scope"):
		return true
	case w.Code == http.StatusUnauthorized:
		return false
	}
	s.t.Fatalf("key on another route: %d %s", w.Code, w.Body)
	return false
}

const readGear = `{"name":"Bike agent","read_scopes":["gear","activities","gear"],"expires_in_days":30}`

func TestExternalAccessLifecycle(t *testing.T) {
	inBothAccountModes(t, func(t *testing.T, s *accessServer) {
		user := s.user(false)
		if got := s.list(user); len(got) != 0 {
			t.Fatalf("new account has %v", got)
		}
		first := s.issue(user, "/agent/accesses", strings.Replace(readGear, "Bike agent", "  Bike agent ", 1))
		if a := first.Access; a.Name != "Bike agent" || a.Status != "active" || !slices.Equal(a.ReadScopes, []string{"activities", "gear"}) ||
			a.LastUsedAt != nil || a.ExpiresAt == nil || time.Until(*a.ExpiresAt).Round(24*time.Hour) != 30*24*time.Hour ||
			!strings.HasPrefix(first.Key, a.KeyPrefix) || len(a.KeyPrefix) != 12 {
			t.Fatalf("created %+v", first)
		}
		second := s.issue(user, "/agent/accesses", `{"name":"Reader","read_scopes":[],"expires_in_days":null}`)
		if second.Access.ExpiresAt != nil || second.Access.ReadScopes == nil {
			t.Fatalf("access without an end = %+v", second.Access)
		}
		if got := s.list(user); len(got) != 2 || got[0].ID != second.Access.ID || got[1].ID != first.Access.ID {
			t.Fatalf("list = %+v", got)
		}
		if !s.valid(first.Key) || !s.valid(second.Key) {
			t.Fatal("a new key is not valid")
		}

		// Changing the rights leaves the key alone, and the key takes the name.
		path := "/agent/accesses/" + first.Access.ID
		var changed externalAccess
		if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodPut, path, `{"name":"Tour agent","read_scopes":["routes"]}`), &changed); err != nil {
			t.Fatal(err)
		}
		if changed.Name != "Tour agent" || !slices.Equal(changed.ReadScopes, []string{"routes"}) || changed.KeyPrefix != first.Access.KeyPrefix || !s.valid(first.Key) {
			t.Fatalf("changed = %+v", changed)
		}
		if n := s.count(`SELECT count(*) FROM user_api_keys WHERE access_id = $1 AND name = 'Tour agent' AND scopes = '{agent:access}'`, first.Access.ID); n != 1 {
			t.Errorf("%d keys carry the new name", n)
		}

		// An expired access works again with a new key; nothing of the old one stays.
		s.exec(`UPDATE user_api_keys SET created_at = now() - interval '2 days', expires_at = now() - interval '1 day' WHERE access_id = $1`, first.Access.ID)
		if got := s.list(user)[1]; got.Status != "expired" || s.valid(first.Key) {
			t.Fatalf("expired access = %+v", got)
		}
		renewed := s.issue(user, path+"/key", `{"expires_in_days":null}`)
		if renewed.Access.Status != "active" || renewed.Access.ExpiresAt != nil || renewed.Access.Name != "Tour agent" ||
			!slices.Equal(renewed.Access.ReadScopes, []string{"routes"}) || !s.valid(renewed.Key) || s.valid(first.Key) {
			t.Fatalf("renewed = %+v", renewed.Access)
		}

		// Access keys are no ordinary API keys.
		var keys struct {
			Keys   []database.APIKeyEntry `json:"api_keys"`
			Active int                    `json:"active_count"`
			Scopes []string               `json:"available_scopes"`
		}
		if err := json.Unmarshal(s.want(http.StatusOK, "", user.token, http.MethodGet, "/auth/api-keys", ""), &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys.Keys) != 0 || keys.Active != 0 || slices.Contains(keys.Scopes, database.AgentAccessKeyScope) {
			t.Errorf("list of the API keys = %+v", keys)
		}
		if w := s.send(user.token, http.MethodPost, "/auth/api-keys", `{"name":"Key","scopes":["agent:access"]}`); w.Code != http.StatusBadRequest {
			t.Errorf("API key with the scope of an access: %d %s", w.Code, w.Body)
		}
		var keyID string
		if err := s.fixture.QueryRow(t.Context(), `SELECT id::text FROM user_api_keys WHERE access_id = $1 AND revoked_at IS NULL`, first.Access.ID).Scan(&keyID); err != nil {
			t.Fatal(err)
		}
		if w := s.send(user.token, http.MethodDelete, "/auth/api-keys/"+keyID, ""); w.Code != http.StatusNotFound || !s.valid(renewed.Key) {
			t.Errorf("access key among the API keys: %d %s", w.Code, w.Body)
		}

		// The administration sees and revokes them.
		admin := s.user(true)
		if body := s.want(http.StatusOK, "", admin.token, http.MethodGet, "/admin/users/"+user.id+"/api-keys", ""); !strings.Contains(string(body), `"Tour agent"`) || strings.Contains(string(body), "Bike agent") {
			t.Errorf("administration sees %s", body)
		}
		s.want(http.StatusOK, "", admin.token, http.MethodDelete, "/admin/users/"+user.id+"/api-keys/"+keyID, "")
		if got := s.list(user)[1]; got.Status != "revoked" || got.KeyPrefix != renewed.Access.KeyPrefix || s.valid(renewed.Key) {
			t.Errorf("revoked access = %+v", got)
		}
		third := s.issue(user, path+"/key", `{"expires_in_days":3650}`)

		s.want(http.StatusNoContent, "", user.token, http.MethodDelete, path, "")
		s.want(http.StatusNotFound, "access_not_found", user.token, http.MethodDelete, path, "")
		if got := s.list(user); len(got) != 1 || got[0].ID != second.Access.ID || s.valid(third.Key) || !s.valid(second.Key) {
			t.Errorf("after ending one access: %+v", got)
		}

		var events []string
		if err := s.fixture.QueryRow(t.Context(), `
			SELECT array_agg(concat_ws(' ', event_type, details->>'name') ORDER BY id) FROM auth_audit_log
			 WHERE user_id = $1 AND details->>'access_id' = $2`, user.id, first.Access.ID).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if want := []string{
			"agent_access_created Bike agent", "agent_access_changed Tour agent",
			"agent_access_key_replaced Tour agent", "agent_access_key_replaced Tour agent", "agent_access_ended Tour agent",
		}; !slices.Equal(events, want) {
			t.Errorf("sign-in log = %q", events)
		}
	})
}

func TestExternalAccessRejectsInvalidRequests(t *testing.T) {
	inBothAccountModes(t, func(t *testing.T, s *accessServer) {
		user := s.user(false)
		access := s.issue(user, "/agent/accesses", readGear).Access
		both := map[string][2]string{
			"no JSON":               {`{`, "invalid_request"},
			"two objects":           {`{"name":"A","read_scopes":[],"expires_in_days":1}{"write_enabled":true}`, "invalid_request"},
			"name missing":          {`{"read_scopes":[],"expires_in_days":1}`, "invalid_name"},
			"name empty":            {`{"name":"  ","read_scopes":[],"expires_in_days":1}`, "invalid_name"},
			"name too long":         {`{"name":"` + strings.Repeat("ä", 101) + `","read_scopes":[],"expires_in_days":1}`, "invalid_name"},
			"name with zero":        {`{"name":"a\u0000b","read_scopes":[],"expires_in_days":1}`, "invalid_name"},
			"scopes missing":        {`{"name":"A","expires_in_days":1}`, "invalid_read_scopes"},
			"unknown scope":         {`{"name":"A","read_scopes":["gear:read"],"expires_in_days":1}`, "invalid_read_scopes"},
			"public is no choice":   {`{"name":"A","read_scopes":["public"],"expires_in_days":1}`, "invalid_read_scopes"},
			"write switch":          {`{"name":"A","read_scopes":[],"expires_in_days":1,"write_enabled":true}`, "write_rights_unsupported"},
			"write switch off":      {`{"name":"A","read_scopes":[],"expires_in_days":1,"write_enabled":false}`, "write_rights_unsupported"},
			"write tools":           {`{"name":"A","read_scopes":[],"expires_in_days":1,"allowed_write_tools":["create_gear"]}`, "write_rights_unsupported"},
			"capability is missing": {`{"name":"A","read_scopes":["documents","documents_text"],"expires_in_days":1}`, "feature_unavailable"},
		}
		for name, test := range both {
			status := http.StatusBadRequest
			if test[1] == "feature_unavailable" {
				status = http.StatusServiceUnavailable
			}
			t.Run(name, func(t *testing.T) {
				s.want(status, test[1], user.token, http.MethodPut, "/agent/accesses/"+access.ID, test[0])
			})
		}
		// The number of new keys is limited per minute, so they are spread over accounts.
		n := 0
		creator := user
		create := func(status int, code, path, body string) {
			t.Helper()
			if n++; n%8 == 0 {
				creator = s.user(false)
			}
			s.want(status, code, creator.token, http.MethodPost, path, body)
		}
		for _, test := range both {
			status := http.StatusBadRequest
			if test[1] == "feature_unavailable" {
				status = http.StatusServiceUnavailable
			}
			create(status, test[1], "/agent/accesses", test[0])
		}
		for _, expiry := range []string{``, `,"expires_in_days":0`, `,"expires_in_days":-1`, `,"expires_in_days":3651`, `,"expires_in_days":"never"`, `,"expires_in_days":1.5`} {
			create(http.StatusBadRequest, "invalid_expiry", "/agent/accesses", `{"name":"A","read_scopes":[]`+expiry+`}`)
		}
		other := s.user(false)
		mine := s.issue(other, "/agent/accesses", readGear)
		for _, body := range []string{`{}`, `{"expires_in_days":0}`, `{"expires_in_days":3651}`} {
			s.want(http.StatusBadRequest, "invalid_expiry", other.token, http.MethodPost, "/agent/accesses/"+mine.Access.ID+"/key", body)
		}
		s.want(http.StatusBadRequest, "write_rights_unsupported", other.token, http.MethodPost, "/agent/accesses/"+mine.Access.ID+"/key", `{"expires_in_days":1,"write_enabled":true}`)
		s.want(http.StatusBadRequest, "invalid_write_scopes", other.token, http.MethodPost, "/agent/accesses/"+mine.Access.ID+"/key", `{"expires_in_days":1,"write_scopes":["gear"]}`)
		if got := s.list(user); len(got) != 1 || got[0].Name != "Bike agent" || !s.valid(mine.Key) {
			t.Errorf("a refused request changed %+v", got)
		}
	})
}

// Every request with an ID reaches the external accesses of the own account
// only. All others get the same answer.
func TestExternalAccessOfOthersIsNotFound(t *testing.T) {
	inBothAccountModes(t, func(t *testing.T, s *accessServer) {
		owner, stranger := s.user(false), s.user(false)
		foreign := s.issue(owner, "/agent/accesses", readGear)
		s.want(http.StatusOK, "", stranger.token, http.MethodPut, "/agent/accesses/assistant", `{"read_scopes":["gear"],"write_enabled":true,"allowed_write_tools":[]}`)
		var assistant string
		if err := s.fixture.QueryRow(t.Context(), `SELECT id::text FROM agent_accesses WHERE user_id = $1 AND kind = 'assistant'`, stranger.id).Scan(&assistant); err != nil {
			t.Fatal(err)
		}
		rows := func() (state string) {
			t.Helper()
			if err := s.fixture.QueryRow(t.Context(), `
				SELECT concat((SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM agent_accesses a WHERE user_id = ANY($1)),
				              (SELECT jsonb_agg(to_jsonb(k) - '{last_used_at,last_used_ip}'::text[] ORDER BY id) FROM user_api_keys k WHERE user_id = ANY($1)))`,
				[]string{owner.id, stranger.id}).Scan(&state); err != nil {
				t.Fatal(err)
			}
			return state
		}
		before := rows()
		answers := map[string]bool{}
		for _, id := range []string{foreign.Access.ID, assistant, uuid.NewString(), "no-id"} {
			for _, request := range [][3]string{
				{http.MethodPut, "", `{"name":"Mine","read_scopes":["health"]}`},
				{http.MethodPost, "/key", `{"expires_in_days":1}`},
				{http.MethodDelete, "", ""},
			} {
				body := s.want(http.StatusNotFound, "access_not_found", stranger.token, request[0], "/agent/accesses/"+id+request[1], request[2])
				answers[strings.ReplaceAll(string(body), id+request[1], "")] = true
			}
		}
		if len(answers) != 1 {
			t.Errorf("the answers differ: %v", answers)
		}
		if after := rows(); after != before || !s.valid(foreign.Key) {
			t.Errorf("rows changed\nfrom %s\nto   %s", before, after)
		}
		// Without the check of the kind the ID of the assistant would be found.
		if n := s.count(`SELECT count(*) FROM agent_accesses WHERE id = $1 AND user_id = $2`, assistant, stranger.id); n != 1 {
			t.Error("the assistant has no row, its case proves nothing")
		}
		if got := s.list(stranger); len(got) != 0 {
			t.Errorf("the list names %+v", got)
		}
	})
}

func TestExternalAccessLimitAndSwitch(t *testing.T) {
	inBothAccountModes(t, func(t *testing.T, s *accessServer) {
		user := s.user(false)
		access := s.issue(user, "/agent/accesses", readGear)
		s.exec(`INSERT INTO agent_accesses (user_id, kind, name, read_scopes) SELECT $1, 'external', 'Agent ' || n, '[]' FROM generate_series(2, 10) n`, user.id)
		s.want(http.StatusConflict, "max_accesses_reached", user.token, http.MethodPost, "/agent/accesses", readGear)
		s.want(http.StatusNoContent, "", user.token, http.MethodDelete, "/agent/accesses/"+s.list(user)[0].ID, "")
		s.issue(user, "/agent/accesses", readGear)

		// Without API keys nothing new is issued, and what exists can end.
		s.router = buildTestRouterWithKeys(t, s.db, false)
		s.want(http.StatusForbidden, "api_keys_disabled", user.token, http.MethodPost, "/agent/accesses", readGear)
		path := "/agent/accesses/" + access.Access.ID
		s.want(http.StatusForbidden, "api_keys_disabled", user.token, http.MethodPost, path+"/key", `{"expires_in_days":1}`)
		if raw := s.want(http.StatusOK, "", user.token, http.MethodGet, "/agent/accesses", ""); !strings.Contains(string(raw), `"api_keys_enabled":false`) {
			t.Errorf("list = %s", raw)
		}
		if w := s.send(access.Key, http.MethodGet, "/gear", ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "api_keys_disabled") {
			t.Errorf("key in an installation without keys: %d %s", w.Code, w.Body)
		}
		s.want(http.StatusOK, "", user.token, http.MethodPut, path, `{"name":"Later","read_scopes":[]}`)
		s.want(http.StatusNoContent, "", user.token, http.MethodDelete, path, "")
	})
}

// The key of an access opens the one route for agents from outside. Each
// other route that looks at credentials refuses it before its handler runs.
func TestExternalAccessKeyOpensOneRoute(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	s := &accessServer{t: t, db: db, fixture: db.Pool}
	saved, err := os.ReadFile(routeListPath)
	if err != nil {
		t.Fatal(err)
	}
	fill := func(segment string) string {
		if strings.HasPrefix(segment, "{") {
			return "00000000-0000-0000-0000-000000000001"
		}
		return strings.ReplaceAll(segment, "*", "x")
	}
	tested, used, opened := 0, 60, 0
	var key string
	for line := range strings.Lines(string(saved)) {
		fields := strings.Fields(line)
		if fields[0] == "none" {
			continue
		}
		// The requests of a key and of an account are limited.
		if used == 60 {
			s.router = buildLiveTestRouter(t, db)
			key, used = s.issue(s.user(true), "/agent/accesses", readGear).Key, 0
		}
		used++
		tested++
		parts := strings.Split(fields[2], "/")
		for i := range parts {
			parts[i] = fill(parts[i])
		}
		req := httptest.NewRequest(fields[1], strings.Join(parts, "/"), strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		switch fields[1] + " " + fields[2] {
		case "POST /api/v1/mcp":
			// This server has no tools; the answer comes from the handler.
			if opened++; w.Code != http.StatusServiceUnavailable {
				t.Errorf("the route for agents: %d %s", w.Code, w.Body)
			}
			continue
		case "POST " + handler.AgentUploadPath:
			// Only a separate upload token can open this route.
			var problem struct{ Error string }
			if w.Code != http.StatusUnauthorized || json.Unmarshal(w.Body.Bytes(), &problem) != nil || problem.Error != "invalid_upload_token" {
				t.Errorf("upload with an access key: %d %s", w.Code, w.Body)
			}
			continue
		}
		refused := strings.Contains(w.Body.String(), "scope") || strings.Contains(w.Body.String(), "session_auth_required")
		if w.Code != http.StatusForbidden || !refused {
			t.Errorf("%s %s with the key of an access: %d %.200s", fields[1], fields[2], w.Code, w.Body)
		}
	}
	if tested < 500 || opened != 1 {
		t.Fatalf("%d routes tested, %d opened", tested, opened)
	}

	// Negative control: an ordinary key with the right scope opens a route, and
	// the database refuses to give that scope to the key of an access.
	user := s.user(false)
	access := s.issue(user, "/agent/accesses", readGear)
	const widen = `UPDATE user_api_keys SET scopes = '{agent:access,gear:read}' WHERE access_id = $1`
	if _, err := s.fixture.Exec(t.Context(), widen, access.Access.ID); err == nil || !strings.Contains(err.Error(), "user_api_keys_access_scope") {
		t.Fatalf("a key of an access got another scope: %v", err)
	}
	tok, err := auth.NewAPIKeySecret()
	if err != nil {
		t.Fatal(err)
	}
	s.exec(`INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes) VALUES ($1, 'gear', $2, $3, '{gear:read}')`, user.id, tok.Prefix, tok.Digest)
	if w := s.send(tok.Text, http.MethodGet, "/gear", ""); w.Code != http.StatusOK {
		t.Fatalf("an API key for equipment: %d %s", w.Code, w.Body)
	}
}

// Ending all keys of an account, locking it and deleting it reach the access
// keys too.
func TestExternalAccessKeysEndWithTheAccount(t *testing.T) {
	inBothAccountModes(t, func(t *testing.T, s *accessServer) {
		user, admin := s.user(false), s.user(true)
		access := s.issue(user, "/agent/accesses", readGear)
		s.want(http.StatusOK, "", admin.token, http.MethodPost, "/admin/users/"+user.id+"/revoke-api-keys", "{}")
		if s.valid(access.Key) || s.list(user)[0].Status != "revoked" {
			t.Error("the access key outlived the revocation of all keys")
		}
		renewed := s.issue(user, "/agent/accesses/"+access.Access.ID+"/key", `{"expires_in_days":1}`)
		s.exec(`UPDATE users SET is_active = false WHERE id = $1`, user.id)
		if s.valid(renewed.Key) {
			t.Error("the access key works for a locked account")
		}
		s.exec(`UPDATE users SET is_active = true, must_change_password = true WHERE id = $1`, user.id)
		if w := s.send(renewed.Key, http.MethodGet, "/gear", ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "password_change_required") {
			t.Errorf("key during a forced password change: %d %s", w.Code, w.Body)
		}
		if _, err := s.db.GetExternalAccess(dbaccount.As(t.Context(), admin.id), admin.id, access.Access.ID); err == nil {
			t.Error("an administrator reads the access of another account")
		}

		leaving := s.user(false)
		last := s.issue(leaving, "/agent/accesses", readGear)
		s.want(http.StatusOK, "", leaving.token, http.MethodDelete, "/auth/account", `{"confirmation":"ACCOUNT LÖSCHEN"}`)
		if s.valid(last.Key) || s.count(`SELECT count(*) FROM user_api_keys WHERE access_id = $1 AND revoked_at IS NULL`, last.Access.ID) != 0 {
			t.Error("the access key outlived the deletion of the account")
		}
	})
}
