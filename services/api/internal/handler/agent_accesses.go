package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

type rightsCatalogScope struct {
	ID                 agent.ReadScope     `json:"id"`
	Kind               agent.ReadScopeKind `json:"kind"`
	Parent             agent.ReadScope     `json:"parent,omitempty"`
	Default            bool                `json:"default"`
	Available          bool                `json:"available"`
	RequiredCapability string              `json:"required_capability,omitempty"`
}

type rightsCatalogWriteTool struct {
	Name                 string            `json:"name"`
	Area                 agent.ReadScope   `json:"area"`
	RequiresAreas        []agent.ReadScope `json:"requires_areas"`
	Destructive          bool              `json:"destructive"`
	Available            bool              `json:"available"`
	RequiredCapabilities []string          `json:"required_capabilities,omitempty"`
}

type rightsCatalogResponse struct {
	ReadScopes []rightsCatalogScope     `json:"read_scopes"`
	WriteTools []rightsCatalogWriteTool `json:"write_tools"`
	// ExternalWriteAreas are the areas a program outside of Skadia can be
	// allowed to change. An area in which it could do nothing is missing.
	ExternalWriteAreas []externalWriteArea `json:"external_write_areas"`
}

type agentAccessResponse struct {
	Kind              string            `json:"kind"`
	ReadScopes        []agent.ReadScope `json:"read_scopes"`
	WriteEnabled      bool              `json:"write_enabled"`
	AllowedWriteTools []string          `json:"allowed_write_tools"`
}

// updateAgentAccessRequest replaces all three fields. Pointers tell a missing
// field from an empty one, so an incomplete request never takes rights away.
type updateAgentAccessRequest struct {
	ReadScopes        *[]string `json:"read_scopes"`
	WriteEnabled      *bool     `json:"write_enabled"`
	AllowedWriteTools *[]string `json:"allowed_write_tools"`
}

// AgentRoutes returns the routes that set what agents may do with the user's
// data.
func (h *Handler) AgentRoutes() http.Handler {
	r := chi.NewRouter()
	r.Get("/rights-catalog", h.GetAgentRightsCatalog)
	r.Get("/accesses/assistant", h.GetAssistantAccess)
	r.Put("/accesses/assistant", h.PutAssistantAccess)
	r.Get("/accesses", h.ListExternalAccesses)
	r.Post("/accesses", h.CreateExternalAccess)
	r.Put("/accesses/{id}", h.PutExternalAccess)
	r.Post("/accesses/{id}/key", h.ReplaceExternalAccessKey)
	r.Delete("/accesses/{id}", h.EndExternalAccess)
	r.Get("/operations", h.ListAgentOperations)
	r.Post("/operations/{id}/approve", h.ApproveAgentOperation)
	r.Post("/operations/{id}/decline", h.DeclineAgentOperation)
	return r
}

// ServeExternalAgents answers a program outside of Skadia.
func (h *Handler) ServeExternalAgents(w http.ResponseWriter, r *http.Request) {
	if h.ExternalAgents == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "external agents are not set up", r.URL.Path)
		return
	}
	h.ExternalAgents.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), uploadURLKey{}, h.uploadURL(r))))
}

// requireAgentSettingsUser returns the user of a settings request within the
// rate limit, or answers the request.
func (h *Handler) requireAgentSettingsUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok || !h.enforceChatRateLimit(w, r, userID, "chat:preferences", 60) {
		return "", false
	}
	return userID, true
}

// agentWriteTools returns the write tools the user of the request can grant.
func (h *Handler) agentWriteTools(ctx context.Context) []agent.WriteToolInfo {
	if h.AgentWriteTools == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(h.AgentWriteTools()), func(tool agent.WriteToolInfo) bool {
		return tool.RequiresAdmin && !middleware.GetIsAdmin(ctx)
	})
}

// GetAgentRightsCatalog handles GET /api/v1/agent/rights-catalog: every scope
// and write tool a user can grant, and whether this installation serves it.
func (h *Handler) GetAgentRightsCatalog(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAgentSettingsUser(w, r); !ok {
		return
	}
	available := func(keys ...string) bool {
		return !slices.ContainsFunc(keys, func(key string) bool {
			return key != "" && h.featureNotAvailableReasonWithContext(r.Context(), key) != ""
		})
	}
	out := rightsCatalogResponse{WriteTools: []rightsCatalogWriteTool{}}
	for _, scope := range agent.ReadScopes() {
		out.ReadScopes = append(out.ReadScopes, rightsCatalogScope{
			ID: scope.ID, Kind: scope.Kind, Parent: scope.Parent, Default: scope.Default,
			Available: available(scope.RequiredCapability), RequiredCapability: scope.RequiredCapability,
		})
	}
	for _, tool := range h.agentWriteTools(r.Context()) {
		out.WriteTools = append(out.WriteTools, rightsCatalogWriteTool{
			Name: tool.Name, Area: tool.Area, RequiresAreas: tool.RequiresAreas, Destructive: tool.Destructive,
			Available: available(tool.RequiredCapabilities...), RequiredCapabilities: tool.RequiredCapabilities,
		})
	}
	out.ExternalWriteAreas = h.externalWriteAreas(available)
	httputil.WriteJSON(w, http.StatusOK, out)
}

// GetAssistantAccess handles GET /api/v1/agent/accesses/assistant.
func (h *Handler) GetAssistantAccess(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	settings, ok := h.loadAssistantAccess(w, r, userID)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, h.assistantAccessResponse(r.Context(), settings))
}

// PutAssistantAccess handles PUT /api/v1/agent/accesses/assistant.
func (h *Handler) PutAssistantAccess(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req updateAgentAccessRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.ReadScopes == nil || req.WriteEnabled == nil || req.AllowedWriteTools == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "read_scopes, write_enabled and allowed_write_tools are required", r.URL.Path)
		return
	}
	h.saveAssistantAccess(w, r, userID, agent.AccessSettings{
		ReadScopes: readScopesFrom(*req.ReadScopes), WriteEnabled: *req.WriteEnabled, AllowedWriteTools: *req.AllowedWriteTools,
	})
}

func (h *Handler) loadAssistantAccess(w http.ResponseWriter, r *http.Request, userID string) (agent.AccessSettings, bool) {
	settings, err := agent.StoredAccess(h.DB)(r.Context(), userID, agent.Assistant())
	if err != nil {
		slog.Error("get assistant access failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get the rights of the assistant", r.URL.Path)
		return agent.AccessSettings{}, false
	}
	return *settings, true
}

// saveAssistantAccess checks and stores new rights and answers the request.
func (h *Handler) saveAssistantAccess(w http.ResponseWriter, r *http.Request, userID string, next agent.AccessSettings) {
	if err := h.checkAccessNames(r.Context(), next); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		return
	}
	current, ok := h.loadAssistantAccess(w, r, userID)
	if !ok {
		return
	}
	if !h.admitReadScopes(w, r, next.ReadScopes, current.ReadScopes) {
		return
	}
	if next.WriteEnabled && !current.WriteEnabled {
		if reason := h.featureNotAvailableReasonWithContext(r.Context(), capabilities.KeyAIAgent); reason != "" {
			writeFeatureUnavailable(w, r, capabilities.KeyAIAgent, reason)
			return
		}
	}
	next = h.knownAccessSettings(r.Context(), next)
	stored := database.AgentAccess{ReadScopes: scopeNames(next.ReadScopes), WriteEnabled: next.WriteEnabled, AllowedWriteTools: next.AllowedWriteTools}
	if err := h.DB.SaveAssistantAccess(r.Context(), userID, stored); err != nil {
		slog.Error("save assistant access failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save the rights of the assistant", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, h.assistantAccessResponse(r.Context(), next))
}

// admitReadScopes checks that this installation serves what an access newly
// reads, or answers the request. Only switching something on needs the
// capability. A stored value may be sent back, or nothing could be saved while
// the capability is missing.
func (h *Handler) admitReadScopes(w http.ResponseWriter, r *http.Request, next, current []agent.ReadScope) bool {
	for _, scope := range agent.ReadScopes() {
		if scope.RequiredCapability == "" || !slices.Contains(next, scope.ID) || slices.Contains(current, scope.ID) {
			continue
		}
		if reason := h.featureNotAvailableReasonWithContext(r.Context(), scope.RequiredCapability); reason != "" {
			writeFeatureUnavailable(w, r, scope.RequiredCapability, reason)
			return false
		}
	}
	return true
}

func (h *Handler) checkAccessNames(ctx context.Context, settings agent.AccessSettings) error {
	scopes := agent.ReadScopes()
	for _, name := range settings.ReadScopes {
		if !slices.ContainsFunc(scopes, func(scope agent.ReadScopeInfo) bool { return scope.ID == name }) {
			return fmt.Errorf("unknown read scope: %q", name)
		}
	}
	tools := h.agentWriteTools(ctx)
	for _, name := range settings.AllowedWriteTools {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("allowed write tools contain an empty name")
		}
		if !slices.ContainsFunc(tools, func(tool agent.WriteToolInfo) bool { return tool.Name == name }) {
			return fmt.Errorf("unknown write tool: %q", name)
		}
	}
	return nil
}

// knownAccessSettings returns the settings in catalog order, without
// duplicates and without names this version does not know. Such names can come
// from an import or a newer version.
func (h *Handler) knownAccessSettings(ctx context.Context, settings agent.AccessSettings) agent.AccessSettings {
	out := agent.AccessSettings{ReadScopes: []agent.ReadScope{}, WriteEnabled: settings.WriteEnabled, AllowedWriteTools: []string{}}
	for _, scope := range agent.ReadScopes() {
		if slices.Contains(settings.ReadScopes, scope.ID) {
			out.ReadScopes = append(out.ReadScopes, scope.ID)
		}
	}
	for _, tool := range h.agentWriteTools(ctx) {
		if slices.Contains(settings.AllowedWriteTools, tool.Name) {
			out.AllowedWriteTools = append(out.AllowedWriteTools, tool.Name)
		}
	}
	return out
}

func (h *Handler) assistantAccessResponse(ctx context.Context, settings agent.AccessSettings) agentAccessResponse {
	known := h.knownAccessSettings(ctx, settings)
	return agentAccessResponse{
		Kind: "assistant", ReadScopes: known.ReadScopes, WriteEnabled: known.WriteEnabled, AllowedWriteTools: known.AllowedWriteTools,
	}
}
