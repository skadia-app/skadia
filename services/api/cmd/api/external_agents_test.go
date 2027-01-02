package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	agenttools "github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const (
	olderProtocol  = "2025-06-18"
	newestProtocol = "2026-07-28"
)

// agentServer is the whole router with the tools behind it, as the server
// starts it.
type agentServer struct {
	*accessServer
	// routing answers the route calculations.
	routing string
	// library is the folder of the files that all instances share.
	library string
}

func withTools(t *testing.T, test func(*testing.T, *agentServer)) {
	routing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","geometry":{"type":"LineString","coordinates":[[11.1,48.1,500],[11.15,48.15,530],[11.2,48.2,510]]},"properties":{"track-length":"13400","filtered ascend":"28"}}]}`))
	}))
	t.Cleanup(routing.Close)
	for _, mode := range []string{"off", "strict"} {
		t.Run(mode, func(t *testing.T) {
			db := &database.DB{Pool: testdb.Open(t)}
			if mode == "strict" {
				db.Pool, db.Accounts = strict.Open(t)
			}
			if err := db.OpenReadonly(t.Context(), readerDSN(t)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(db.ReadonlyPool.Close)
			s := &agentServer{&accessServer{t: t, db: db, fixture: testdb.Open(t)}, routing.URL, t.TempDir()}
			s.router = s.instance(true)
			test(t, s)
		})
	}
}

// readerDSN gives the tools as many connections on every machine, enough for
// two places per account.
func readerDSN(t *testing.T) string {
	t.Helper()
	dsn, err := url.Parse(testdb.ReadonlyDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("pool_max_conns", "8")
	dsn.RawQuery = query.Encode()
	return dsn.String()
}

// instance is one more process on the same database.
func (s *agentServer) instance(keys bool) http.Handler {
	segments, profiles := s.t.TempDir(), s.t.TempDir()
	for _, file := range []string{filepath.Join(segments, "E10_N45.rd5"), filepath.Join(profiles, "hiking-mountain.brf")} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	return buildTestRouterWith(s.t, s.db, keys, func(cfg *config.Config, h *handler.Handler) {
		cfg.BRouterURL, cfg.BRouterSegmentsDir, cfg.BRouterProfilesDir = s.routing, segments, profiles
		h.Config = &handler.HandlerConfig{BRouterURL: cfg.BRouterURL}
		h.ShadowFS = shadowfs.NewUnifiedShadowFS(s.db.Pool, shadowfs.NewLocalBackend(s.library), nil, "local", s.library, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
		wireAgent(h, cfg)
		// It holds a connection of the pool that ends with the test.
		s.t.Cleanup(h.Confirm.Close)
	})
}

type agentReply struct {
	status       int
	raw          string
	cacheControl string
	Result       struct {
		Tools   []struct{ Name string }
		Content []struct{ Text string }
		IsError bool
	}
	Error *struct{ Message string }
}

func (r agentReply) text() string {
	if len(r.Result.Content) != 1 {
		return r.raw
	}
	return r.Result.Content[0].Text
}

func (r agentReply) tools() (names []string) {
	for _, tool := range r.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func (s *agentServer) post(router http.Handler, credential, version, method, name, body string) agentReply {
	s.t.Helper()
	return s.send(s.t.Context(), router, credential, version, method, name, body)
}

func (s *agentServer) send(ctx context.Context, router http.Handler, credential, version, method, name, body string) (got agentReply) {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/mcp", strings.NewReader(body))
	for key, value := range map[string]string{
		"Authorization": "Bearer " + credential, "Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"Mcp-Protocol-Version": version, "Mcp-Method": method, "Mcp-Name": name,
	} {
		if value != "" {
			req.Header.Set(key, value)
		}
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	res := w.Result()
	_ = res.Body.Close()
	got.status, got.raw = res.StatusCode, w.Body.String()
	got.cacheControl = res.Header.Get("Cache-Control")
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	return got
}

func (s *agentServer) offer(key string) agentReply {
	s.t.Helper()
	return s.post(s.router, key, olderProtocol, "tools/list", "", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
}

func callMessage(tool, args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
}

func (s *agentServer) use(key, tool, args string) agentReply {
	s.t.Helper()
	return s.post(s.router, key, olderProtocol, "tools/call", tool, callMessage(tool, args))
}

func (s *agentServer) access(user accessUser, scopes ...string) issuedAccess {
	s.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": "Synthetic agent", "read_scopes": scopes, "expires_in_days": nil})
	return s.issue(user, "/agent/accesses", string(body))
}

// assistant reads beside the router, through the same connections.
func (s *agentServer) assistant() *agenttools.Gateway {
	reg := agenttools.NewRegistry()
	agenttools.RegisterAll(reg)
	return agenttools.NewGateway(reg, &agenttools.Deps{DB: s.db, Readonly: s.db.ReadonlyPool, SQLAgent: agent.NewSQLAgent(s.db), Access: agent.StoredAccess(s.db), Audit: agent.NewAuditWriter(s.db)})
}

// asks is a tool call of the assistant.
func (s *agentServer) asks(user accessUser, tool, args string) agent.ToolRuntimeResult {
	s.t.Helper()
	got, err := s.assistant().Read(s.t.Context(), agenttools.ReadRequest{
		UserID: user.id, Access: agent.Assistant(), SessionID: uuid.NewString(), ToolCallID: "call", ToolName: tool, Args: json.RawMessage(args)})
	if err != nil {
		s.t.Fatal(err)
	}
	return got.Result
}

// offered are the tools the assistant has for a user.
func (s *agentServer) offered(user accessUser) []string {
	s.t.Helper()
	catalog, err := s.assistant().Catalog(s.t.Context(), agent.ToolCatalogRequest{UserID: user.id, Access: agent.Assistant(), SQLEnabled: true})
	if err != nil {
		s.t.Fatal(err)
	}
	var names []string
	for _, tool := range catalog.Visible {
		names = append(names, tool.Name)
	}
	return names
}

const queryGear = `{"sql":"SELECT name FROM gear"}`

// Two accesses and the assistant of one account have rights of their own in
// the list, in a call and in a free query, and a change of one leaves the
// others alone.
func TestExternalAgentsHaveRightsOfTheirOwn(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user, stranger := s.user(false), s.user(false)
		s.exec(`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic Bike', 'bike', 'bike')`, user.id)
		s.exec(`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Foreign Bike', 'bike', 'bike')`, stranger.id)
		gear, sport := s.access(user, "gear", "sql"), s.access(user, "activities", "sql")
		plain := s.access(user, "gear")
		s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/assistant", `{"read_scopes":["health"],"write_enabled":false,"allowed_write_tools":[]}`)

		has := func(name string, tools []string, want, not []string) {
			t.Helper()
			for _, tool := range want {
				if !slices.Contains(tools, tool) {
					t.Errorf("%s lacks %s: %v", name, tool, tools)
				}
			}
			for _, tool := range not {
				if slices.Contains(tools, tool) {
					t.Errorf("%s has %s", name, tool)
				}
			}
		}
		check := func() {
			t.Helper()
			has("gear access", s.offer(gear.Key).tools(), []string{"gear_list", "run_sql"}, []string{"query_activities", "get_health_status"})
			has("sport access", s.offer(sport.Key).tools(), []string{"query_activities", "run_sql"}, []string{"gear_list", "get_health_status"})
			has("access without queries", s.offer(plain.Key).tools(), []string{"gear_list"}, []string{"run_sql"})
			has("assistant", s.offered(user), []string{"get_health_status"}, []string{"gear_list", "query_activities", "run_sql"})

			for tool, args := range map[string]string{"gear_list": `{}`, "run_sql": queryGear} {
				if got := s.use(gear.Key, tool, args); got.Result.IsError || !strings.Contains(got.text(), "Synthetic Bike") || strings.Contains(got.text(), "Foreign") {
					t.Errorf("%s with the right: %s", tool, got.text())
				}
				if got := s.use(sport.Key, tool, args); strings.Contains(got.text(), "Bike") || !got.Result.IsError {
					t.Errorf("%s without the right: %s", tool, got.text())
				}
			}
			if got := s.use(sport.Key, "gear_list", `{}`); got.Error != nil || !strings.Contains(got.text(), "may not read what it needs: gear") {
				t.Errorf("the refusal does not name the area: %s", got.raw)
			}
			if got := s.use(plain.Key, "run_sql", queryGear); !got.Result.IsError || !strings.Contains(got.text(), "sql") {
				t.Errorf("free query without the right: %s", got.text())
			}
		}
		check()
		// Every third access changes, the first two and the assistant do not.
		s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/"+plain.Access.ID, `{"name":"Synthetic agent","read_scopes":["health"]}`)
		has("changed access", s.offer(plain.Key).tools(), []string{"get_health_status"}, []string{"gear_list"})
		s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/"+plain.Access.ID, `{"name":"Synthetic agent","read_scopes":["gear"]}`)
		check()

		// The log names the access as the session and has a number per call.
		if n := s.count(`SELECT count(DISTINCT tool_call_id) FROM agent_audit_log WHERE user_id = $1 AND session_id = $2 AND tool_name = 'run_sql'`, user.id, gear.Access.ID); n != 2 {
			t.Errorf("%d queries of the access in the log, want 2", n)
		}
	})
}

// What ends an access or takes a right from it counts from the next request
// on, in every process.
func TestExternalAgentsEndAtOnce(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user, admin := s.user(false), s.user(true)
		s.exec(`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic Bike', 'bike', 'bike')`, user.id)
		second := s.instance(true)
		reads := func(key string) (answers [2]agentReply) {
			for i, router := range []http.Handler{s.router, second} {
				answers[i] = s.post(router, key, olderProtocol, "tools/call", "gear_list", callMessage("gear_list", `{}`))
			}
			return answers
		}
		for name, end := range map[string]struct {
			status int
			part   string
			run    func(access issuedAccess)
		}{
			"right taken away": {http.StatusOK, "may not read", func(a issuedAccess) {
				s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/"+a.Access.ID, `{"name":"Synthetic agent","read_scopes":["activities"]}`)
			}},
			"ended": {http.StatusUnauthorized, "", func(a issuedAccess) {
				s.want(http.StatusNoContent, "", user.token, http.MethodDelete, "/agent/accesses/"+a.Access.ID, "")
			}},
			"key replaced": {http.StatusUnauthorized, "", func(a issuedAccess) {
				s.issue(user, "/agent/accesses/"+a.Access.ID+"/key", `{"expires_in_days":null}`)
			}},
			"expired": {http.StatusUnauthorized, "", func(a issuedAccess) {
				s.exec(`UPDATE user_api_keys SET created_at = now() - interval '2 days', expires_at = now() - interval '1 second' WHERE access_id = $1`, a.Access.ID)
			}},
			"keys revoked": {http.StatusUnauthorized, "", func(issuedAccess) {
				s.want(http.StatusOK, "", admin.token, http.MethodPost, "/admin/users/"+user.id+"/revoke-api-keys", "{}")
			}},
		} {
			access := s.access(user, "gear")
			for _, got := range reads(access.Key) {
				if got.Result.IsError || !strings.Contains(got.text(), "Synthetic Bike") {
					t.Fatalf("%s: before: %d %s", name, got.status, got.raw)
				}
			}
			end.run(access)
			for i, got := range reads(access.Key) {
				if got.status != end.status || !strings.Contains(got.raw, end.part) || strings.Contains(got.raw, "Synthetic Bike") {
					t.Errorf("%s on server %d: %d %s", name, i+1, got.status, got.raw)
				}
			}
			s.exec(`DELETE FROM agent_accesses WHERE id = $1`, access.Access.ID)
		}

		last := s.access(user, "gear")
		s.exec(`UPDATE users SET is_active = false WHERE id = $1`, user.id)
		for i, got := range reads(last.Key) {
			if got.status != http.StatusUnauthorized {
				t.Errorf("locked account on server %d: %d %s", i+1, got.status, got.raw)
			}
		}
		s.exec(`UPDATE users SET is_active = true WHERE id = $1`, user.id)
		second = s.instance(false)
		if got := reads(last.Key); got[0].status != http.StatusOK || got[1].status != http.StatusForbidden || !strings.Contains(got[1].raw, "api_keys_disabled") {
			t.Errorf("installation without keys: %d %s, then %d %s", got[0].status, got[0].raw, got[1].status, got[1].raw)
		}
	})
}

// Sessions and ordinary API keys do not get in, whatever they may do.
func TestExternalAgentsNeedTheKeyOfAnAccess(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user, admin := s.user(false), s.user(true)
		ordinary := func(owner accessUser, scopes string) string {
			t.Helper()
			key, err := auth.NewAPIKeySecret()
			if err != nil {
				t.Fatal(err)
			}
			s.exec(`INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at) VALUES ($1, 'ordinary', $2, $3, $4::text[], now() + interval '1 day')`, owner.id, key.Prefix, key.Digest, scopes)
			return key.Text
		}
		for name, credential := range map[string]string{
			"session": user.token, "session of an administrator": admin.token,
			"key":                     ordinary(user, "{activities:read,gear:read,health:read,routes:read}"),
			"key for administration":  ordinary(admin, "{admin:full,admin:ops}"),
			"key for everything else": ordinary(admin, "{activities:write,gear:write,health:write,routes:write,admin:full}"),
		} {
			for _, got := range []agentReply{s.offer(credential), s.use(credential, "gear_list", `{}`)} {
				if got.status != http.StatusForbidden || len(got.Result.Tools)+len(got.Result.Content) > 0 {
					t.Errorf("%s: %d %s", name, got.status, got.raw)
				}
			}
		}
		if got := s.offer(""); got.status != http.StatusUnauthorized {
			t.Errorf("nobody: %d %s", got.status, got.raw)
		}
		if got := s.offer(s.access(user, "gear").Key); got.status != http.StatusOK || len(got.Result.Tools) == 0 {
			t.Errorf("key of an access: %d %s", got.status, got.raw)
		}
	})

	// A server without a sign-in would let everybody in, so it has no such route.
	router := buildTestRouterWith(t, nil, true, func(cfg *config.Config, _ *handler.Handler) { cfg.DevAuth = true })
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/mcp", strings.NewReader("{}")))
	if w.Code != http.StatusNotFound {
		t.Errorf("without a sign-in: %d %s", w.Code, w.Body)
	}
}

// Without an area to change no request leads to a change, and none leaves a
// confirmation behind.
func TestExternalAgentsChangeNothing(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		var all []string
		for _, scope := range agent.ReadScopes() {
			if scope.RequiredCapability == "" {
				all = append(all, string(scope.ID))
			}
		}
		access := s.access(user, all...)
		// The rights of the assistant open no change either.
		s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/assistant", `{"read_scopes":["gear","tags"],"write_enabled":true,"allowed_write_tools":["create_gear","create_tag"]}`)
		offered := s.offer(access.Key).tools()
		reg := agenttools.NewRegistry()
		agenttools.RegisterAll(reg)
		left := func() int {
			return s.count(`SELECT (SELECT count(*) FROM gear WHERE user_id = $1) + (SELECT count(*) FROM tags WHERE user_id = $1)
				+ (SELECT count(*) FROM agent_audit_log WHERE user_id = $1)`, user.id)
		}
		before, writes := left(), 0
		for _, tool := range reg.WriteTools() {
			writes++
			if slices.Contains(offered, tool.Name) {
				t.Errorf("the list offers %s", tool.Name)
			}
			got := s.use(access.Key, tool.Name, `{"request_id":"synthetic:01","name":"Synthetic","type":"bike"}`)
			if got.status != http.StatusOK || got.Error != nil || !got.Result.IsError ||
				!strings.Contains(got.text(), "cannot make this change") && !strings.Contains(got.text(), "not available for this access") && !strings.Contains(got.text(), "may not change this area") {
				t.Errorf("%s: %d %s", tool.Name, got.status, got.raw)
			}
		}
		if after := left(); after != before || writes < 20 {
			t.Errorf("%d rows left behind by %d tools", after-before, writes)
		}
		// Negative control: the assistant has the tools, and a query is logged.
		if got := s.offered(user); !slices.Contains(got, "create_gear") {
			t.Errorf("the assistant has no change either: %v", got)
		}
		if got := s.use(access.Key, "run_sql", queryGear); got.Result.IsError || left() != before+1 {
			t.Errorf("a query leaves %d rows: %s", left()-before, got.raw)
		}
	})
}

func TestExternalAgentsSendOneMessage(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		key := s.access(user, "gear", "sql").Key
		logged := func() int { return s.count(`SELECT count(*) FROM agent_audit_log WHERE user_id = $1`, user.id) }
		// Claimed versions count as little as the version in the header.
		for _, version := range []string{"", "2024-11-05", "2025-03-26", olderProtocol, newestProtocol} {
			body := "[" + callMessage("run_sql", queryGear) + "," + callMessage("run_sql", queryGear) + "]"
			if got := s.post(s.router, key, version, "tools/call", "run_sql", body); got.status != http.StatusBadRequest || logged() != 0 {
				t.Errorf("batch in %q: %d %s, %d queries", version, got.status, got.raw, logged())
			}
		}
		if got := s.use(key, "run_sql", queryGear); got.Result.IsError || logged() != 1 {
			t.Errorf("one message: %s, %d queries", got.raw, logged())
		}
	})
}

// Two places and a route between them, with coordinates only. Nothing is
// stored, and what the assistant has stored stays its own.
func TestExternalAgentsPlanARoute(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		for name, at := range map[string][2]float64{"Synthetic Depot": {48.1, 11.1}, "Synthetic Cabin": {48.2, 11.2}} {
			s.exec(`INSERT INTO tags (user_id, name, color, text_color, category, lat, lng) VALUES ($1, $2, '#6366F1', '#FFFFFF', 'standort', $3, $4)`, user.id, name, at[0], at[1])
		}
		key := s.access(user, "routes", "planning").Key
		place := func(name string) (lat, lng any) {
			t.Helper()
			got := s.use(key, "resolve_user_location", `{"query":"`+name+`"}`)
			var found struct {
				Candidates []map[string]any `json:"candidates"`
			}
			if err := json.Unmarshal([]byte(got.text()), &found); err != nil || len(found.Candidates) == 0 {
				t.Fatalf("%s: %v, %s", name, err, got.raw)
			}
			if _, ref := found.Candidates[0]["ref"]; ref || found.Candidates[0]["route_point"] != "lat_lng" {
				t.Errorf("%s: %v", name, found.Candidates[0])
			}
			return found.Candidates[0]["lat"], found.Candidates[0]["lng"]
		}
		fromLat, fromLng := place("Synthetic Depot")
		toLat, toLng := place("Synthetic Cabin")
		got := s.use(key, "plan_route_between", fmt.Sprintf(`{"from":{"lat":%v,"lng":%v},"to":{"lat":%v,"lng":%v},"profile_key":"hiking-mountain"}`, fromLat, fromLng, toLat, toLng))
		if got.Result.IsError || !strings.Contains(got.text(), `"LineString"`) || strings.Contains(got.text(), "preview_token") || !strings.Contains(got.text(), `"distance_m":13367.2`) {
			t.Errorf("route: %s", got.raw)
		}
		if n := s.count(`SELECT count(*) FROM agent_route_references WHERE user_id = $1`, user.id); n != 0 {
			t.Errorf("%d references stored", n)
		}

		// The assistant finds the same place and keeps a reference to it, which
		// says nothing to an access from outside.
		inside := s.asks(user, "resolve_user_location", `{"query":"Synthetic Depot"}`)
		var found struct {
			Candidates []struct{ Ref string } `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(inside.Summary), &found); err != nil || len(found.Candidates) == 0 || found.Candidates[0].Ref == "" {
			t.Fatalf("the assistant has no reference: %v, %s", err, inside.Summary)
		}
		got = s.use(key, "plan_route_between", `{"from":{"ref":"`+found.Candidates[0].Ref+`"},"to":{"lat":48.2,"lng":11.2},"profile_key":"hiking-mountain"}`)
		if !got.Result.IsError || !strings.Contains(got.text(), "lat and lng") {
			t.Errorf("reference of the assistant: %s", got.raw)
		}
		if n := s.count(`SELECT count(*) FROM agent_route_references WHERE user_id = $1`, user.id); n != len(found.Candidates) {
			t.Errorf("%d references of the assistant are left, want %d", n, len(found.Candidates))
		}
	})
}

// Programs that ask for a lot at once, and some that hang up, neither hold up
// the assistant nor keep a calculation running that nobody waits for.
func TestExternalAgentsLeaveRoomForTheAssistant(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		var calculating atomic.Int32
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Before the first route the server asks whether the service is there.
			if strings.HasPrefix(r.URL.Query().Get("lonlats"), "0,0|") {
				return
			}
			calculating.Add(1)
			defer calculating.Add(-1)
			// Only a request without a rest of its body notices the end.
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}))
		t.Cleanup(slow.Close)
		s.routing = slow.URL
		s.router = s.instance(true)

		first, second := s.user(false), s.user(false)
		for _, user := range []accessUser{first, second} {
			s.exec(`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Synthetic Bike', 'bike', 'bike')`, user.id)
			s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/assistant", `{"read_scopes":["gear","sql"],"write_enabled":false,"allowed_write_tools":[]}`)
		}
		ctx, hangUp := context.WithCancel(t.Context())
		defer hangUp()
		var outside sync.WaitGroup
		for _, key := range []string{s.access(first, "routes", "planning").Key, s.access(second, "routes", "planning").Key} {
			for range 6 {
				outside.Go(func() {
					message := callMessage("plan_route_between", `{"from":{"lat":48.1,"lng":11.1},"to":{"lat":48.2,"lng":11.2},"profile_key":"hiking-mountain"}`)
					s.send(ctx, s.router, key, olderProtocol, "tools/call", "plan_route_between", message)
				})
			}
		}
		reach := func(want int32) {
			t.Helper()
			for end := time.Now().Add(5 * time.Second); calculating.Load() != want; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%d calculations run, want %d", calculating.Load(), want)
				}
			}
		}
		reach(1)
		key := s.access(second, "gear", "sql").Key
		start := time.Now()
		for range 20 {
			if got := s.asks(first, "run_sql", queryGear); !strings.Contains(got.Summary, "Synthetic Bike") {
				t.Errorf("assistant: %s", got.Summary)
			}
			if got := s.use(key, "gear_list", `{}`); !strings.Contains(got.text(), "Synthetic Bike") {
				t.Errorf("other call from outside: %s", got.raw)
			}
		}
		if took := time.Since(start); took > 5*time.Second || calculating.Load() != 1 {
			t.Errorf("20 reads took %s beside %d calculations", took, calculating.Load())
		}
		hangUp()
		outside.Wait()
		reach(0)
	})
}

// A result says in its text that third parties can have written part of it.
func TestExternalAgentsSeeForeignText(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		s.exec(`INSERT INTO segments (created_by, name, sport_group, segment_type, visibility, distance_m) VALUES ($1, 'Synthetic Climb', 'cycling', 'trail', 'private', 1200)`, user.id)
		defer s.exec(`DELETE FROM segments WHERE created_by = $1`, user.id)
		key := s.access(user, "activities", "gear").Key
		for tool, foreign := range map[string]bool{"query_segments": true, "gear_list": false} {
			got := s.use(key, tool, `{}`)
			if got.Result.IsError || strings.HasPrefix(got.text(), "Note: this result can contain text written by third parties.") != foreign {
				t.Errorf("%s: %s", tool, got.raw)
			}
		}
	})
}

// A client of the protocol library finds its way with nothing but the address
// and the key, over a real connection whose server sits behind another name.
func TestExternalAgentsWithAClient(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		s.exec(`UPDATE users SET timezone = 'Pacific/Auckland' WHERE id = $1`, user.id)
		access := s.access(user, "gear", "sql")
		server := httptest.NewServer(s.router)
		defer server.Close()
		client := mcp.NewClient(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: server.URL + "/api/v1/mcp", HTTPClient: &http.Client{Transport: keyed{access.Key}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if text := session.InitializeResult().Instructions; !strings.Contains(text, "Pacific/Auckland") || !strings.Contains(text, "- health:") || strings.Contains(text, "- gear:") {
			t.Errorf("instructions = %s", text)
		}
		list, err := session.ListTools(t.Context(), nil)
		if err != nil || len(list.Tools) == 0 || list.CacheScope != "private" {
			t.Fatalf("list = %+v, %v", list, err)
		}
		call := func(name string, args map[string]any) string {
			t.Helper()
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil || result.IsError || len(result.Content) != 1 {
				t.Fatalf("%s failed: %v", name, err)
			}
			return result.Content[0].(*mcp.TextContent).Text
		}
		call("gear_list", map[string]any{})
		var tables map[string][]agent.SQLColumn
		if json.Unmarshal([]byte(call("describe_sql", map[string]any{})), &tables) != nil || len(tables["gear"]) == 0 || tables["activities"] != nil {
			t.Fatal("unexpected schema for gear access")
		}
		text := call("run_sql", map[string]any{"sql": "SELECT repeat('ä', 190000) AS label FROM generate_series(1, 3)"})
		notice, page, ok := strings.Cut(text, "\n\n")
		if !ok || !strings.Contains(notice, "third parties") || !json.Valid([]byte(page)) || !strings.Contains(page, `"count":2`) || !strings.Contains(page, `"has_more":true`) {
			t.Errorf("incomplete page: %.160s", text)
		}
	})
}

// keyed sends the key of an access, and the name a proxy would pass on.
type keyed struct{ key string }

func (k keyed) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header = maps.Clone(r.Header)
	r.Header.Set("Authorization", "Bearer "+k.key)
	r.Host = "skadia.example"
	return http.DefaultTransport.RoundTrip(r)
}

// A running client sees rights changes and workshop takeover on the next call.
func TestExternalSQLDescription(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		access := s.access(user, "activities", "sql")
		const name = "describe_sql"
		if !slices.Contains(s.offer(access.Key).tools(), name) || slices.Contains(s.offered(user), name) {
			t.Fatal("wrong audience for schema")
		}
		schema := func() map[string][]agent.SQLColumn {
			t.Helper()
			got := s.use(access.Key, name, `{}`)
			var tables map[string][]agent.SQLColumn
			if got.Result.IsError || json.Unmarshal([]byte(got.text()), &tables) != nil {
				t.Fatalf("schema: %.160s", got.text())
			}
			return tables
		}
		tables := schema()
		if len(tables["activities"]) == 0 || len(tables["osm_ways"]) == 0 || tables["gear"] != nil || tables["health_sleep"] != nil || tables["users"] != nil {
			t.Error("wrong sources for activity access")
		}
		if !slices.ContainsFunc(tables["activities"], func(c agent.SQLColumn) bool { return c.Name == "avg_speed_ms" && c.Unit == "m/s" && c.Hint != "" }) {
			t.Error("speed lacks unit or explanation")
		}
		if slices.ContainsFunc(tables["segment_efforts"], func(c agent.SQLColumn) bool { return c.Name == "personal_rank" }) {
			t.Error("hidden column offered")
		}
		change := func(scopes string) {
			s.want(http.StatusOK, "", user.token, http.MethodPut, "/agent/accesses/"+access.Access.ID, `{"name":"Synthetic agent","read_scopes":`+scopes+`}`)
		}
		change(`["gear","sql"]`)
		tables = schema()
		if tables["activities"] != nil || len(tables["gear_service_events"]) == 0 {
			t.Error("stale areas")
		}
		s.exec(`INSERT INTO workshop_accounts(user_id,taken_over_at) VALUES($1,now()) ON CONFLICT(user_id) DO UPDATE SET taken_over_at=now()`, user.id)
		tables = schema()
		if tables["gear_service_events"] != nil || tables["gear_service_intervals"] != nil || len(tables["gear"]) == 0 {
			t.Error("stale workshop sources")
		}
		change(`["gear"]`)
		if slices.Contains(s.offer(access.Key).tools(), name) || !s.use(access.Key, name, `{}`).Result.IsError {
			t.Error("still available after revocation")
		}
	})
}
