package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const defaultAccessJSON = `{"kind":"assistant","read_scopes":["activities","health","gear","documents","photos","planning","routes","tags","sql"],"write_enabled":false,"allowed_write_tools":[]}`

func accessTestHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	registry := tools.NewRegistry()
	tools.RegisterAll(registry)
	h.AgentWriteTools = registry.WriteTools
	return h, insertTestUser(t, pool)
}

func accessRequest(t *testing.T, h *Handler, method, path, userID, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.AgentRoutes().ServeHTTP(w, chatPrefsRequest(t, method, path, userID, []byte(body)))
	return w
}

func mustAnswer(t *testing.T, w *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status = %d, want %d: %s", w.Code, status, w.Body.String())
	}
	if want != "" && strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("body = %s\nwant   %s", w.Body.String(), want)
	}
}

func TestAssistantAccessDefaultsAndPut(t *testing.T) {
	h, userID := accessTestHandler(t)
	enableMLServiceForTest(t)
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""), 200, defaultAccessJSON)

	// Duplicates go, the order is that of the catalog, whatever the request says.
	const saved = `{"kind":"assistant","read_scopes":["activities","gear","documents","documents_text"],"write_enabled":true,"allowed_write_tools":["rename_activity","create_gear"]}`
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, `{
		"kind": "something else",
		"read_scopes": ["documents_text", "gear", "documents", "gear", "activities"],
		"write_enabled": true,
		"allowed_write_tools": ["create_gear", "rename_activity", "create_gear"]
	}`), 200, saved)
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""), 200, saved)

	const closed = `{"kind":"assistant","read_scopes":[],"write_enabled":false,"allowed_write_tools":[]}`
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID,
		`{"read_scopes":[],"write_enabled":false,"allowed_write_tools":[]}`), 200, closed)
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""), 200, closed)
}

func TestAssistantAccessRejectsInvalidRequests(t *testing.T) {
	h, userID := accessTestHandler(t)
	for name, body := range map[string]string{
		"no JSON":              `{`,
		"unknown scope":        `{"read_scopes":["activities","workshop"],"write_enabled":false,"allowed_write_tools":[]}`,
		"public is no choice":  `{"read_scopes":["public"],"write_enabled":false,"allowed_write_tools":[]}`,
		"empty scope":          `{"read_scopes":[""],"write_enabled":false,"allowed_write_tools":[]}`,
		"unknown tool":         `{"read_scopes":[],"write_enabled":true,"allowed_write_tools":["rename_activity","delete_activity"]}`,
		"read tool":            `{"read_scopes":[],"write_enabled":true,"allowed_write_tools":["run_sql"]}`,
		"empty tool name":      `{"read_scopes":[],"write_enabled":true,"allowed_write_tools":[" "]}`,
		"scopes missing":       `{"write_enabled":false,"allowed_write_tools":[]}`,
		"write switch missing": `{"read_scopes":[],"allowed_write_tools":[]}`,
		"write tools missing":  `{"read_scopes":[],"write_enabled":false}`,
		"scopes no list":       `{"read_scopes":"activities","write_enabled":false,"allowed_write_tools":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, body), 400, "")
		})
	}
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""), 200, defaultAccessJSON)
}

// Only switching something on needs the capability. Otherwise nothing could
// be saved any more once an installation loses it.
func TestAssistantAccessCapabilityOnlyForSwitchingOn(t *testing.T) {
	h, userID := accessTestHandler(t)
	unavailable := func(body string) {
		t.Helper()
		w := accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, body)
		mustAnswer(t, w, http.StatusServiceUnavailable, "")
		if !strings.Contains(w.Body.String(), `"code":"feature_unavailable"`) {
			t.Fatalf("body = %s", w.Body.String())
		}
	}
	const (
		textOn  = `{"read_scopes":["documents","documents_text"],"write_enabled":false,"allowed_write_tools":[]}`
		bothOn  = `{"read_scopes":["documents","documents_text"],"write_enabled":true,"allowed_write_tools":[]}`
		nothing = `{"read_scopes":[],"write_enabled":false,"allowed_write_tools":[]}`
	)
	h.Config = &HandlerConfig{DeploymentProfile: "full"}
	unavailable(textOn)

	// A stored right may be sent back while other values change.
	if err := h.DB.SaveAssistantAccess(context.Background(), userID, database.AgentAccess{
		ReadScopes: []string{"documents", "documents_text"},
	}); err != nil {
		t.Fatal(err)
	}
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, bothOn), 200, "")
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, nothing), 200, "")
	unavailable(textOn)
}

func TestAssistantAccessLeavesOutUnknownStoredNames(t *testing.T) {
	h, userID := accessTestHandler(t)
	ctx := context.Background()
	if err := h.DB.SaveAssistantAccess(ctx, userID, database.AgentAccess{
		ReadScopes: []string{"later_scope", "gear"}, WriteEnabled: true, AllowedWriteTools: []string{"later_tool", "create_gear"},
	}); err != nil {
		t.Fatal(err)
	}
	const known = `{"kind":"assistant","read_scopes":["gear"],"write_enabled":true,"allowed_write_tools":["create_gear"]}`
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""), 200, known)
	stored, err := h.DB.GetAssistantAccess(ctx, userID)
	if err != nil || !slices.Contains(stored.ReadScopes, "later_scope") {
		t.Fatalf("reading changed the stored rights: %+v, %v", stored, err)
	}
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, known), 200, known)
}

func TestAssistantAccessIsPerUser(t *testing.T) {
	h, owner := accessTestHandler(t)
	other := insertTestUser(t, h.DB.Pool)
	const own = `{"kind":"assistant","read_scopes":["gear"],"write_enabled":false,"allowed_write_tools":[]}`
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", owner, own), 200, own)
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", other, ""), 200, defaultAccessJSON)
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", other,
		`{"user_id":"`+owner+`","read_scopes":["tags"],"write_enabled":false,"allowed_write_tools":[]}`), 200, "")
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", owner, ""), 200, own)
	mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/"+owner, other, ""), http.StatusMethodNotAllowed, "")

	for _, path := range []string{"/accesses/assistant", "/rights-catalog"} {
		w := httptest.NewRecorder()
		h.AgentRoutes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		mustAnswer(t, w, http.StatusUnauthorized, "")
	}
}

func TestRightsCatalog(t *testing.T) {
	h, userID := accessTestHandler(t)
	h.Config = &HandlerConfig{DeploymentProfile: "full"}
	w := accessRequest(t, h, http.MethodGet, "/rights-catalog", userID, "")
	mustAnswer(t, w, 200, "")
	var catalog rightsCatalogResponse
	if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}

	var scopes []string
	for _, scope := range catalog.ReadScopes {
		scopes = append(scopes, string(scope.ID))
		if scope.ID == agent.ScopeDocumentsText {
			want := rightsCatalogScope{ID: "documents_text", Kind: "option", Parent: "documents", RequiredCapability: "document_ml"}
			if scope != want {
				t.Errorf("document text = %+v, want %+v", scope, want)
			}
		} else if !scope.Default || !scope.Available {
			t.Errorf("scope %+v, want on by default and available", scope)
		}
	}
	if want := []string{"activities", "health", "gear", "documents", "documents_text", "photos", "planning", "routes", "tags", "sql"}; !slices.Equal(scopes, want) {
		t.Errorf("scopes = %v, want %v", scopes, want)
	}

	if len(catalog.WriteTools) != 28 {
		t.Errorf("catalog has %d write tools, want 28", len(catalog.WriteTools))
	}
	requires := map[string][]agent.ReadScope{
		"create_gear":                         {"gear"},
		"batch_set_activity_gear":             {"activities", "gear"},
		"apply_automation_rule_retroactively": {"activities", "tags"},
		"create_routing_profile_variant":      {"planning"},
	}
	for _, tool := range catalog.WriteTools {
		if !slices.Contains(tool.RequiresAreas, tool.Area) {
			t.Errorf("%s is listed under %s but does not need it", tool.Name, tool.Area)
		}
		if want, ok := requires[tool.Name]; ok {
			if !reflect.DeepEqual(tool.RequiresAreas, want) {
				t.Errorf("%s requires %v, want %v", tool.Name, tool.RequiresAreas, want)
			}
			delete(requires, tool.Name)
		}
		if tool.Name == "create_routing_profile_variant" && (tool.Available || !slices.Equal(tool.RequiredCapabilities, []string{capabilities.KeyBadRouter})) {
			t.Errorf("tool without its capability = %+v", tool)
		}
	}
	if len(requires) != 0 {
		t.Errorf("catalog lacks %v", requires)
	}
}

func TestRightsCatalogShowsAdminToolsOnlyToAdmins(t *testing.T) {
	h, userID := accessTestHandler(t)
	h.AgentWriteTools = func() []agent.WriteToolInfo {
		return []agent.WriteToolInfo{{Name: "admin_only", Area: agent.ScopeGear, RequiresAreas: []agent.ReadScope{agent.ScopeGear}, RequiresAdmin: true}}
	}
	w := accessRequest(t, h, http.MethodGet, "/rights-catalog", userID, "")
	mustAnswer(t, w, 200, "")
	if strings.Contains(w.Body.String(), "admin_only") {
		t.Error("the catalog names an admin tool to a normal user")
	}
}

// Settings requests must not use up the message quota.
func TestAgentSettingsDoNotConsumeChatSendRateLimit(t *testing.T) {
	h, userID := accessTestHandler(t)
	for range 10 {
		mustAnswer(t, accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""), 200, "")
	}
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-1","message":"Hallo"}`)))
	if w.Code == http.StatusTooManyRequests {
		t.Fatalf("message was rate-limited by settings requests: %s", w.Body.String())
	}
}

// The older routes for these settings are gone.
func TestChatPreferenceRoutesAreGone(t *testing.T) {
	h, userID := accessTestHandler(t)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := httptest.NewRecorder()
		h.ChatRoutes().ServeHTTP(w, chatPrefsRequest(t, method, "/preferences", userID, []byte(`{}`)))
		mustAnswer(t, w, http.StatusNotFound, "")
	}
}

// A stored list with an element that is no text must not close everything.
func TestStoredAccessSurvivesOddElements(t *testing.T) {
	h, userID := accessTestHandler(t)
	ctx := context.Background()
	if err := h.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO agent_accesses (user_id, kind, read_scopes) VALUES ($1, 'assistant', '["gear", 5]')`, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	settings, err := agent.StoredAccess(h.DB)(ctx, userID, agent.Assistant())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(settings.ReadScopes, []agent.ReadScope{agent.ScopeGear}) {
		t.Fatalf("read scopes = %v, want gear", settings.ReadScopes)
	}
}

// A tool that needs an administrator cannot be granted by anyone else.
func TestAdminWriteToolsAreGrantedByAdminsOnly(t *testing.T) {
	h, userID := accessTestHandler(t)
	h.AgentWriteTools = func() []agent.WriteToolInfo {
		return []agent.WriteToolInfo{{Name: "admin_change", Area: agent.ScopeGear, RequiresAreas: []agent.ReadScope{agent.ScopeGear}, RequiresAdmin: true}}
	}
	const grant = `{"read_scopes":["gear"],"write_enabled":true,"allowed_write_tools":["admin_change"]}`
	mustAnswer(t, accessRequest(t, h, http.MethodPut, "/accesses/assistant", userID, grant), 400, "")
	for method, path := range map[string]string{http.MethodGet: "/rights-catalog", http.MethodPut: "/accesses/assistant"} {
		r := chatPrefsRequest(t, method, path, insertTestUser(t, h.DB.Pool), []byte(grant))
		w := httptest.NewRecorder()
		h.AgentRoutes().ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), middleware.IsAdminKey, true)))
		mustAnswer(t, w, 200, "")
		if !strings.Contains(w.Body.String(), "admin_change") {
			t.Errorf("%s %s as an administrator = %s", method, path, w.Body.String())
		}
	}
	if w := accessRequest(t, h, http.MethodGet, "/rights-catalog", userID, ""); strings.Contains(w.Body.String(), "admin_change") {
		t.Errorf("catalog = %s", w.Body.String())
	}
	if err := h.DB.SaveAssistantAccess(t.Context(), userID, database.AgentAccess{AllowedWriteTools: []string{"admin_change"}}); err != nil {
		t.Fatal(err)
	}
	if w := accessRequest(t, h, http.MethodGet, "/accesses/assistant", userID, ""); strings.Contains(w.Body.String(), "admin_change") {
		t.Errorf("rights = %s", w.Body.String())
	}
}
