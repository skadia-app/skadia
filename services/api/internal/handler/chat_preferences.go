package handler

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// chatPreferences is the older view of the assistant's rights: the switch for
// document text and the write settings. It keeps all other read scopes.
type chatPreferences struct {
	ChatExposeDocumentExtractedData bool     `json:"chat_expose_document_extracted_data"`
	ChatWriteToolsEnabled           bool     `json:"chat_write_tools_enabled"`
	ChatAllowedWriteTools           []string `json:"chat_allowed_write_tools"`
}

func (h *Handler) chatPreferencesResponse(settings agent.AccessSettings) chatPreferences {
	known := h.knownAccessSettings(settings)
	return chatPreferences{
		ChatExposeDocumentExtractedData: slices.Contains(known.ReadScopes, agent.ScopeDocumentsText),
		ChatWriteToolsEnabled:           known.WriteEnabled,
		ChatAllowedWriteTools:           known.AllowedWriteTools,
	}
}

// GetChatPreferences handles GET /api/v1/chat/preferences.
func (h *Handler) GetChatPreferences(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	settings, ok := h.loadAssistantAccess(w, r, userID)
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, h.chatPreferencesResponse(settings))
}

// PutChatPreferences handles PUT /api/v1/chat/preferences.
func (h *Handler) PutChatPreferences(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req chatPreferences
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	settings, ok := h.loadAssistantAccess(w, r, userID)
	if !ok {
		return
	}
	next := agent.AccessSettings{WriteEnabled: req.ChatWriteToolsEnabled, AllowedWriteTools: req.ChatAllowedWriteTools}
	for _, scope := range h.knownAccessSettings(settings).ReadScopes {
		if scope != agent.ScopeDocumentsText {
			next.ReadScopes = append(next.ReadScopes, scope)
		}
	}
	if req.ChatExposeDocumentExtractedData {
		next.ReadScopes = append(next.ReadScopes, agent.ScopeDocumentsText)
	}
	h.saveAssistantAccess(w, r, userID, next, func(saved agent.AccessSettings) any {
		return h.chatPreferencesResponse(saved)
	})
}
