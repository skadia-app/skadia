package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// fakeModelResolver resolves the tool model per user; users without an
// entry have no model.
type fakeModelResolver struct {
	models map[string]string
}

func (f fakeModelResolver) Resolve(_ context.Context, userID, _ string) (agent.LLMConfig, error) {
	name, ok := f.models[userID]
	if !ok {
		return agent.LLMConfig{}, fmt.Errorf("no model")
	}
	return agent.LLMConfig{BackendType: "openai", BaseURL: "https://llm.example.test/v1", Model: name}, nil
}

func identityOf(t *testing.T, modelName string) agent.ModelIdentity {
	t.Helper()
	identity, err := agent.ModelIdentityFor(agent.LLMConfig{BackendType: "openai", BaseURL: "https://llm.example.test/v1", Model: modelName})
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	return identity
}

func setTestTrustCap(t *testing.T, pool *pgxpool.Pool, level string) {
	t.Helper()
	ctx := context.Background()
	if level == "" {
		if _, err := pool.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, agent.MaxAutoConfirmLevelSettingKey); err != nil {
			t.Fatalf("clear cap: %v", err)
		}
		return
	}
	if err := agent.StoreMaxAutoConfirmLevel(ctx, &database.DB{Pool: pool}, agent.TrustLevel(level), ""); err != nil {
		t.Fatalf("set cap: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = $1`, agent.MaxAutoConfirmLevelSettingKey)
	})
}

// grantLevelBody is a PUT /write-trust body that names the model the client
// showed, as every grant must.
func grantLevelBody(t *testing.T, level, modelName string) string {
	t.Helper()
	confirm := ""
	if level == "auto_all" {
		confirm = `,"confirm_auto_all":true`
	}
	return `{"level":"` + level + `"` + confirm + `,"expected_identity_hash":"` + identityOf(t, modelName).Hash + `"}`
}

// grantSessionBody is a session PUT body that grants auto_single for the
// named model.
func grantSessionBody(t *testing.T, modelName string) string {
	t.Helper()
	return `{"auto_confirm_single":true,"expected_identity_hash":"` + identityOf(t, modelName).Hash + `"}`
}

// requireHashRequired fails unless w is 400
// chat_write_trust.expected_identity_hash_required.
func requireHashRequired(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), writeTrustErrHashRequired) {
		t.Fatalf("response = %d %s, want 400 %s", w.Code, w.Body.String(), writeTrustErrHashRequired)
	}
}

type writeTrustTestEnv struct {
	pool  *pgxpool.Pool
	h     *Handler
	userA string
	userB string
}

func newWriteTrustTestEnv(t *testing.T) writeTrustTestEnv {
	t.Helper()
	pool := fusionTestPool(t)
	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.LLMResolver = fakeModelResolver{models: map[string]string{userA: "model-a", userB: "model-a"}}
	setTestTrustCap(t, pool, "")
	return writeTrustTestEnv{pool: pool, h: h, userA: userA, userB: userB}
}

func (env writeTrustTestEnv) do(t *testing.T, method, target, userID, body string) (*httptest.ResponseRecorder, chatWriteTrustResponse) {
	t.Helper()
	var raw []byte
	if body != "" {
		raw = []byte(body)
	}
	w := httptest.NewRecorder()
	env.h.ChatRoutes().ServeHTTP(w, chatPrefsRequest(t, method, target, userID, raw))
	var resp chatWriteTrustResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s %s: %v (%s)", method, target, err, w.Body.String())
		}
	}
	return w, resp
}

func TestChatWriteTrustDefaultsToAsk(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	w, resp := env.do(t, http.MethodGet, "/write-trust", env.userA, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", w.Code, w.Body.String())
	}
	if derefStr(resp.ActiveModelLabel) != "model-a" || resp.Level != "ask" || resp.EffectiveLevel != "ask" ||
		derefStr(resp.InactiveReason) != agent.AutoConfirmModelNotTrusted || resp.MaxLevel != "auto_single" ||
		resp.AutoAllAvailable || len(resp.Models) != 0 || resp.Session != nil {
		t.Fatalf("defaults = %s", w.Body.String())
	}
	if derefStr(resp.ActiveIdentityHash) != identityOf(t, "model-a").Hash {
		t.Fatalf("active hash = %v", resp.ActiveIdentityHash)
	}
	if strings.Contains(w.Body.String(), "llm.example.test") {
		t.Fatalf("response exposes the API host: %s", w.Body.String())
	}
}

func TestChatWriteTrustSetListRemoveAndUserIsolation(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	w, resp := env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_single", "model-a"))
	if w.Code != http.StatusOK || resp.Level != "auto_single" || resp.EffectiveLevel != "auto_single" || resp.InactiveReason != nil {
		t.Fatalf("PUT auto_single = %d %s", w.Code, w.Body.String())
	}
	if len(resp.Models) != 1 || !resp.Models[0].Active || resp.Models[0].ModelLabel != "model-a" || resp.Models[0].Level != "auto_single" {
		t.Fatalf("models = %+v", resp.Models)
	}

	// The same model of another user stays at ask.
	if _, other := env.do(t, http.MethodGet, "/write-trust", env.userB, ""); other.Level != "ask" || len(other.Models) != 0 {
		t.Fatalf("user B sees %+v", other)
	}
	// User B cannot remove user A's level.
	hash := identityOf(t, "model-a").Hash
	if w, _ := env.do(t, http.MethodDelete, "/write-trust/models/"+hash, env.userB, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE by B = %d", w.Code)
	}
	if _, still := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); still.Level != "auto_single" {
		t.Fatalf("user B removed user A's level: %+v", still)
	}

	// Another model starts with ask; the stored model stays listed.
	env.h.LLMResolver = fakeModelResolver{models: map[string]string{env.userA: "model-b"}}
	_, switched := env.do(t, http.MethodGet, "/write-trust", env.userA, "")
	if switched.Level != "ask" || derefStr(switched.InactiveReason) != agent.AutoConfirmModelNotTrusted ||
		len(switched.Models) != 1 || switched.Models[0].Active || switched.Models[0].ModelLabel != "model-a" {
		t.Fatalf("after model switch = %+v", switched)
	}

	// Remove the stored level of the inactive model.
	w, removed := env.do(t, http.MethodDelete, "/write-trust/models/"+hash, env.userA, "")
	if w.Code != http.StatusOK || len(removed.Models) != 0 {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body.String())
	}

	// ask removes the row of the active model.
	env.h.LLMResolver = fakeModelResolver{models: map[string]string{env.userA: "model-a"}}
	env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_single", "model-a"))
	// ask only lowers trust and needs no expected_identity_hash.
	if w, cleared := env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"ask"}`); w.Code != http.StatusOK || cleared.Level != "ask" || len(cleared.Models) != 0 {
		t.Fatalf("PUT ask = %d %s", w.Code, w.Body.String())
	}
}

func TestChatWriteTrustAutoAllNeedsInstanceAndConfirmation(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	w, _ := env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_all", "model-a"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), writeTrustErrInstanceLimit) {
		t.Fatalf("auto_all under default cap = %d %s", w.Code, w.Body.String())
	}
	setTestTrustCap(t, env.pool, "auto_all")
	w, _ = env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"auto_all"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), writeTrustErrConfirmationNeeded) {
		t.Fatalf("auto_all without confirmation = %d %s", w.Code, w.Body.String())
	}
	w, resp := env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_all", "model-a"))
	if w.Code != http.StatusOK || resp.Level != "auto_all" || resp.EffectiveLevel != "auto_all" || !resp.AutoAllAvailable {
		t.Fatalf("auto_all = %d %s", w.Code, w.Body.String())
	}
	// Lowering the cap keeps the stored level but limits it.
	setTestTrustCap(t, env.pool, "auto_single")
	if _, capped := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); capped.Level != "auto_all" || capped.EffectiveLevel != "auto_single" || derefStr(capped.InactiveReason) != agent.AutoConfirmInstanceLimit {
		t.Fatalf("capped = %+v", capped)
	}
	setTestTrustCap(t, env.pool, "ask")
	if _, off := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); off.EffectiveLevel != "ask" || derefStr(off.InactiveReason) != agent.AutoConfirmInstanceLimit {
		t.Fatalf("cap ask = %+v", off)
	}
	if w, _ := env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_single", "model-a")); w.Code != http.StatusConflict {
		t.Fatalf("auto_single under cap ask = %d", w.Code)
	}
}

func TestChatWriteTrustValidation(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	cases := []struct {
		method, target, body string
		want                 int
	}{
		{http.MethodPut, "/write-trust", `{"level":"always"}`, http.StatusBadRequest},
		{http.MethodPut, "/write-trust", `not json`, http.StatusBadRequest},
		{http.MethodPut, "/write-trust", `{"level":"` + strings.Repeat("a", 5000) + `"}`, http.StatusBadRequest},
		{http.MethodDelete, "/write-trust/models/ABC", "", http.StatusBadRequest},
		{http.MethodDelete, "/write-trust/models/" + strings.Repeat("G", 64), "", http.StatusBadRequest},
		{http.MethodGet, "/write-trust?session_id=nope", "", http.StatusBadRequest},
		{http.MethodPut, "/sessions/nope/write-trust", `{"auto_confirm_single":true}`, http.StatusBadRequest},
		// Well-formed IDs of missing sessions are not found, in both.
		{http.MethodGet, "/write-trust?session_id=" + missingSessionID, "", http.StatusNotFound},
		{http.MethodPut, "/sessions/" + missingSessionID + "/write-trust", grantSessionBody(t, "model-a"), http.StatusNotFound},
		{http.MethodPut, "/sessions/" + missingSessionID + "/write-trust", `{"auto_confirm_single":false}`, http.StatusNotFound},
		{http.MethodPut, "/write-trust", `{"level":"auto_single","expected_identity_hash":"ABC"}`, http.StatusBadRequest},
		{http.MethodPut, "/write-trust", `{"level":"auto_single","expected_identity_hash":""}`, http.StatusBadRequest},
		{http.MethodPut, "/write-trust", `{"level":"auto_single","expected_identity_hash":"` + strings.Repeat("A", 64) + `"}`, http.StatusBadRequest},
		{http.MethodPut, "/sessions/" + missingSessionID + "/write-trust", `{"auto_confirm_single":true,"expected_identity_hash":"xyz"}`, http.StatusBadRequest},
		{http.MethodPut, "/sessions/" + missingSessionID + "/write-trust", `{"auto_confirm_single":false,"expected_identity_hash":"xyz"}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		if w, _ := env.do(t, c.method, c.target, env.userA, c.body); w.Code != c.want {
			t.Errorf("%s %s = %d, want %d (%s)", c.method, c.target, w.Code, c.want, w.Body.String())
		}
	}
	if w, _ := env.do(t, http.MethodGet, "/write-trust", "", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("GET without user = %d, want 401", w.Code)
	}
	// A grant without expected_identity_hash is refused before the model
	// lookup.
	for _, body := range []string{`{"level":"auto_single"}`, `{"level":"auto_all","confirm_auto_all":true}`} {
		w, _ := env.do(t, http.MethodPut, "/write-trust", env.userA, body)
		requireHashRequired(t, w)
	}
	w, _ := env.do(t, http.MethodPut, "/sessions/"+missingSessionID+"/write-trust", env.userA, `{"auto_confirm_single":true}`)
	requireHashRequired(t, w)
	// Without a resolvable model nothing can be set.
	env.h.LLMResolver = fakeModelResolver{}
	w, _ = env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_single", "model-a"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), writeTrustErrModelUnavailable) {
		t.Fatalf("PUT without model = %d %s", w.Code, w.Body.String())
	}
	if _, resp := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); resp.ActiveModelLabel != nil || derefStr(resp.InactiveReason) != writeTrustModelUnavailable {
		t.Fatalf("GET without model = %+v", resp)
	}
}

const missingSessionID = "00000000-0000-4000-8000-0000000000ff"

// modelChangedHash returns details.active_identity_hash of a
// chat_write_trust.model_changed response, failing on any other response.
func modelChangedHash(t *testing.T, w *httptest.ResponseRecorder) any {
	t.Helper()
	var body struct {
		Error   string         `json:"error"`
		Details map[string]any `json:"details"`
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error != writeTrustErrModelChanged {
		t.Fatalf("response = %d %s, want 409 %s", w.Code, w.Body.String(), writeTrustErrModelChanged)
	}
	active, ok := body.Details["active_identity_hash"]
	if !ok {
		t.Fatalf("model_changed without details.active_identity_hash: %s", w.Body.String())
	}
	return active
}

func TestChatWriteTrustExpectedIdentityHash(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	hashA, hashB := identityOf(t, "model-a").Hash, identityOf(t, "model-b").Hash

	// Matching hash: the level is stored.
	w, resp := env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"auto_single","expected_identity_hash":"`+hashA+`"}`)
	if w.Code != http.StatusOK || resp.Level != "auto_single" {
		t.Fatalf("matching hash = %d %s", w.Code, w.Body.String())
	}
	// The model changed between showing and saving: nothing is stored.
	env.h.LLMResolver = fakeModelResolver{models: map[string]string{env.userA: "model-b"}}
	w, _ = env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"auto_single","expected_identity_hash":"`+hashA+`"}`)
	if active := modelChangedHash(t, w); active != hashB {
		t.Fatalf("details.active_identity_hash = %v, want %s", active, hashB)
	}
	if _, now := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); now.Level != "ask" || len(now.Models) != 1 || now.Models[0].IdentityHash != hashA {
		t.Fatalf("mismatch stored a level for the new model: %+v", now)
	}
	// A grant without the field is refused; nothing is stored.
	w, _ = env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"auto_single"}`)
	requireHashRequired(t, w)
	if _, now := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); now.Level != "ask" {
		t.Fatalf("absent hash stored a level: %+v", now)
	}
	// ask without the field applies to the active model.
	if w, resp := env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"ask"}`); w.Code != http.StatusOK || resp.Level != "ask" {
		t.Fatalf("ask without hash = %d %s", w.Code, w.Body.String())
	}
	// Without an active model the existing error stays.
	env.h.LLMResolver = fakeModelResolver{}
	if w, _ := env.do(t, http.MethodPut, "/write-trust", env.userA, `{"level":"ask","expected_identity_hash":"`+hashA+`"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), writeTrustErrModelUnavailable) {
		t.Fatalf("no model = %d %s", w.Code, w.Body.String())
	}
}

func TestChatSessionWriteTrustExpectedIdentityHash(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	session, err := (&database.DB{Pool: env.pool}).CreateSession(context.Background(), env.userA)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	path := "/sessions/" + session.ID + "/write-trust"
	hashA, hashB := identityOf(t, "model-a").Hash, identityOf(t, "model-b").Hash

	if w, resp := env.do(t, http.MethodPut, path, env.userA, `{"auto_confirm_single":true,"expected_identity_hash":"`+hashA+`"}`); w.Code != http.StatusOK || !resp.Session.AutoConfirmSingle {
		t.Fatalf("matching hash = %d %s", w.Code, w.Body.String())
	}
	env.h.LLMResolver = fakeModelResolver{models: map[string]string{env.userA: "model-b"}}
	w, _ := env.do(t, http.MethodPut, path, env.userA, `{"auto_confirm_single":true,"expected_identity_hash":"`+hashA+`"}`)
	if active := modelChangedHash(t, w); active != hashB {
		t.Fatalf("details.active_identity_hash = %v, want %s", active, hashB)
	}
	state, err := agent.NewPostgresTrustStore(&database.DB{Pool: env.pool}).SessionState(context.Background(), env.userA, session.ID)
	if err != nil || state.AutoConfirmIdentity != hashA {
		t.Fatalf("mismatch changed the stored grant: %+v, %v", state, err)
	}
	// A grant without the field is refused.
	w, _ = env.do(t, http.MethodPut, path, env.userA, `{"auto_confirm_single":true}`)
	requireHashRequired(t, w)
	// Clearing needs neither the hash nor an active model; a sent hash is
	// not compared.
	env.h.LLMResolver = fakeModelResolver{}
	if w, resp := env.do(t, http.MethodPut, path, env.userA, `{"auto_confirm_single":false,"expected_identity_hash":"`+hashB+`"}`); w.Code != http.StatusOK || resp.Session.AutoConfirmSingle {
		t.Fatalf("clear without a model = %d %s", w.Code, w.Body.String())
	}
	if state, err := agent.NewPostgresTrustStore(&database.DB{Pool: env.pool}).SessionState(context.Background(), env.userA, session.ID); err != nil || state.AutoConfirmIdentity != "" {
		t.Fatalf("clear left the grant: %+v, %v", state, err)
	}
	if w, resp := env.do(t, http.MethodPut, path, env.userA, `{"auto_confirm_single":false}`); w.Code != http.StatusOK || resp.Session.AutoConfirmSingle {
		t.Fatalf("clear without hash = %d %s", w.Code, w.Body.String())
	}
}

// TestChatWriteTrustReadsAndChangesUseSeparateRateLimits: exhausting the
// read limit leaves changes possible.
func TestChatWriteTrustReadsAndChangesUseSeparateRateLimits(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	for range 60 {
		if allowed, _ := env.h.allowChatRateLimit(context.Background(), env.userA, writeTrustReadBucket, 60); !allowed {
			t.Fatal("read bucket exhausted early")
		}
	}
	if w, _ := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("GET over the read limit = %d, want 429", w.Code)
	}
	if w, _ := env.do(t, http.MethodPut, "/write-trust", env.userA, grantLevelBody(t, "auto_single", "model-a")); w.Code != http.StatusOK {
		t.Fatalf("PUT after exhausted reads = %d %s", w.Code, w.Body.String())
	}
	if w, _ := env.do(t, http.MethodDelete, "/write-trust/models/"+identityOf(t, "model-a").Hash, env.userA, ""); w.Code != http.StatusOK {
		t.Fatalf("DELETE after exhausted reads = %d %s", w.Code, w.Body.String())
	}
}

func TestChatSessionWriteTrustGrantAndForeignContent(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	ctx := context.Background()
	db := &database.DB{Pool: env.pool}
	session, err := db.CreateSession(ctx, env.userA)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	path := "/sessions/" + session.ID + "/write-trust"

	// Another user cannot grant or read the session.
	if w, _ := env.do(t, http.MethodPut, path, env.userB, grantSessionBody(t, "model-a")); w.Code != http.StatusNotFound {
		t.Fatalf("grant by user B = %d", w.Code)
	}
	if w, _ := env.do(t, http.MethodGet, "/write-trust?session_id="+session.ID, env.userB, ""); w.Code != http.StatusNotFound {
		t.Fatalf("read by user B = %d", w.Code)
	}
	if w, _ := env.do(t, http.MethodPut, path, env.userA, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing flag = %d", w.Code)
	}

	w, resp := env.do(t, http.MethodPut, path, env.userA, grantSessionBody(t, "model-a"))
	if w.Code != http.StatusOK || resp.Session == nil || !resp.Session.AutoConfirmSingle || resp.Level != "ask" || resp.EffectiveLevel != "auto_single" || resp.InactiveReason != nil {
		t.Fatalf("grant = %d %s", w.Code, w.Body.String())
	}
	state, err := agent.NewPostgresTrustStore(db).SessionState(ctx, env.userA, session.ID)
	if err != nil || state.AutoConfirmIdentity != identityOf(t, "model-a").Hash {
		t.Fatalf("stored grant = %+v, %v", state, err)
	}

	// The grant belongs to the model it was given for.
	env.h.LLMResolver = fakeModelResolver{models: map[string]string{env.userA: "model-b"}}
	if _, other := env.do(t, http.MethodGet, "/write-trust?session_id="+session.ID, env.userA, ""); other.Session.AutoConfirmSingle || other.EffectiveLevel != "ask" {
		t.Fatalf("grant applies to another model: %+v", other)
	}
	env.h.LLMResolver = fakeModelResolver{models: map[string]string{env.userA: "model-a"}}

	// Third-party text in the session stops automation.
	if err := agent.NewPostgresTrustStore(db).MarkForeignContentSeen(ctx, env.userA, session.ID); err != nil {
		t.Fatalf("mark: %v", err)
	}
	_, foreign := env.do(t, http.MethodGet, "/write-trust?session_id="+session.ID, env.userA, "")
	if !foreign.Session.ForeignContent || foreign.EffectiveLevel != "ask" || derefStr(foreign.InactiveReason) != agent.AutoConfirmForeignContent {
		t.Fatalf("foreign = %+v", foreign)
	}

	// Clearing the grant; a cap of ask refuses a new grant.
	if _, cleared := env.do(t, http.MethodPut, path, env.userA, `{"auto_confirm_single":false}`); cleared.Session.AutoConfirmSingle {
		t.Fatalf("cleared = %+v", cleared)
	}
	setTestTrustCap(t, env.pool, "ask")
	if w, _ := env.do(t, http.MethodPut, path, env.userA, grantSessionBody(t, "model-a")); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), writeTrustErrInstanceLimit) {
		t.Fatalf("grant under cap ask = %d %s", w.Code, w.Body.String())
	}
}

func adminLimitRouter(h *Handler) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/v1/admin", func(r chi.Router) {
		r.Use(middleware.RequireAdmin())
		r.Get("/llm-config/max-auto-confirm-level", h.GetAdminChatWriteTrustLimit)
		r.Put("/llm-config/max-auto-confirm-level", h.PutAdminChatWriteTrustLimit)
	})
	return r
}

func adminLimitRequest(method, userID string, isAdmin bool, body string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/admin/llm-config/max-auto-confirm-level", strings.NewReader(body))
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, userID)
	ctx = context.WithValue(ctx, middleware.IsAdminKey, isAdmin)
	return req.WithContext(ctx)
}

func TestAdminChatWriteTrustLimit(t *testing.T) {
	env := newWriteTrustTestEnv(t)
	t.Cleanup(func() { setTestTrustCap(t, env.pool, "") })
	adminID := insertTestUser(t, env.pool, WithIsAdmin(true))
	router := adminLimitRouter(env.h)

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, adminLimitRequest(method, env.userA, false, `{"max_auto_confirm_level":"auto_all"}`))
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s by non-admin = %d", method, w.Code)
		}
	}

	w := httptest.NewRecorder()
	router.ServeHTTP(w, adminLimitRequest(http.MethodGet, adminID, true, ""))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"max_auto_confirm_level":"auto_single"`) || !strings.Contains(w.Body.String(), `"default_level":"auto_single"`) {
		t.Fatalf("GET default = %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, adminLimitRequest(http.MethodPut, adminID, true, `{"max_auto_confirm_level":"everything"}`))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT invalid = %d", w.Code)
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, adminLimitRequest(http.MethodPut, adminID, true, `{"max_auto_confirm_level":"auto_all"}`))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"max_auto_confirm_level":"auto_all"`) {
		t.Fatalf("PUT auto_all = %d %s", w.Code, w.Body.String())
	}
	var (
		value     string
		encrypted bool
		updatedBy *string
	)
	if err := env.pool.QueryRow(context.Background(), `SELECT value, encrypted, updated_by::text FROM server_settings WHERE key = $1`, agent.MaxAutoConfirmLevelSettingKey).Scan(&value, &encrypted, &updatedBy); err != nil {
		t.Fatalf("read setting: %v", err)
	}
	if value != "auto_all" || encrypted || updatedBy == nil || *updatedBy != adminID {
		t.Fatalf("stored setting = %q encrypted=%v by=%v", value, encrypted, updatedBy)
	}
	// The user endpoint sees the new cap at once.
	if _, resp := env.do(t, http.MethodGet, "/write-trust", env.userA, ""); resp.MaxLevel != "auto_all" || !resp.AutoAllAvailable {
		t.Fatalf("user view after admin change = %+v", resp)
	}
}
