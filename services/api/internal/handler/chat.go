package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type chatPreferencesResponse struct {
	ChatExposeDocumentExtractedData bool     `json:"chat_expose_document_extracted_data"`
	ChatWriteToolsEnabled           bool     `json:"chat_write_tools_enabled"`
	ChatAllowedWriteTools           []string `json:"chat_allowed_write_tools"`
}

type updateChatPreferencesRequest struct {
	ChatExposeDocumentExtractedData bool     `json:"chat_expose_document_extracted_data"`
	ChatWriteToolsEnabled           bool     `json:"chat_write_tools_enabled"`
	ChatAllowedWriteTools           []string `json:"chat_allowed_write_tools"`
}

var chatWriteToolCatalog = map[string]bool{
	"create_gear":                         true,
	"update_gear_metadata":                true,
	"retire_gear":                         true,
	"set_activity_gear":                   true,
	"batch_set_activity_gear":             true,
	"update_activity_metadata":            true,
	"rename_activity":                     true,
	"tag_activity":                        true,
	"bulk_tag_activities":                 true,
	"record_health_metric":                true,
	"create_tag":                          true,
	"update_tag":                          true,
	"delete_tag":                          true,
	"merge_tags":                          true,
	"create_automation_rule":              true,
	"update_automation_rule":              true,
	"delete_automation_rule":              true,
	"enable_automation_rule":              true,
	"disable_automation_rule":             true,
	"apply_automation_rule_retroactively": true,
	"add_gear_component":                  true,
	"update_gear_component_status":        true,
	"record_gear_service_event":           true,
	"create_chain_rotation":               true,
	"update_gear_default_predicates":      true,
	"create_routing_profile_variant":      true,
	"save_planned_route":                  true,
	"start_recompute_activities":          true,
}

// chatRateLimiter tracks per-bucket, per-user message rates in memory as a
// zero-value-safe fallback when PostgreSQL rate limiting is unavailable.
type chatRateLimiter struct {
	mu     sync.Mutex
	counts map[string][]time.Time
}

// Allow returns true if key has not exceeded maxPerMin requests in the last
// minute, and records the current request if allowed.
func (rl *chatRateLimiter) Allow(key string, maxPerMin int) bool {
	if maxPerMin <= 0 {
		return false
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.counts == nil {
		rl.counts = make(map[string][]time.Time)
	}

	now := time.Now()
	cutoff := now.Add(-time.Minute)

	times := rl.counts[key]
	var recent []time.Time
	for _, t := range times {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	// Cleanup: remove map entry entirely when no recent requests remain, preventing unbounded growth.
	if len(recent) == 0 {
		delete(rl.counts, key)
	}
	if len(recent) >= maxPerMin {
		rl.counts[key] = recent
		return false
	}
	rl.counts[key] = append(recent, now)
	return true
}

// allowChatRateLimit enforces a per-user per-minute rate limit via PostgreSQL
// agent_rate_limits (shared across replicas), with strict error handling:
//   - canceled context -> fail-closed (never allow)
//   - PG FK violation 23503 (deleted user) -> userDeleted=true (caller returns 401)
//   - transient DB errors or non-UUID synthetic test users -> per-handler fallback keyed by (bucket, userID)
func (h *Handler) allowChatRateLimit(ctx context.Context, userID, bucket string, maxPerMin int) (allowed bool, userDeleted bool) {
	if ctx.Err() != nil {
		return false, false
	}
	if h.DB != nil && h.DB.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := h.DB.AllowAgentRateLimit(ctx, userID, bucket, time.Minute, maxPerMin)
			if err == nil {
				return res.Allowed, false
			}
			if ctx.Err() != nil {
				return false, false
			}
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" {
				return false, true
			}
			slog.Warn("chat rate limit DB check failed; falling back to in-memory limiter", "bucket", bucket, "error", err)
		}
	}
	return h.chatFallbackRL.Allow(bucket+":"+userID, maxPerMin), false
}

func (h *Handler) enforceChatRateLimit(w http.ResponseWriter, r *http.Request, userID, bucket string, maxPerMin int) bool {
	allowed, userDeleted := h.allowChatRateLimit(r.Context(), userID, bucket, maxPerMin)
	if userDeleted {
		httputil.WriteError(w, http.StatusUnauthorized, "Unauthorized", "user not found", r.URL.Path)
		return false
	}
	if !allowed {
		if r.Context().Err() != nil {
			return false
		}
		httputil.WriteError(w, http.StatusTooManyRequests, "Too Many Requests", fmt.Sprintf("rate limit exceeded (%d/min)", maxPerMin), r.URL.Path)
		return false
	}
	return true
}

// ChatRoutes returns a chi.Router with all chat-related routes.
func (h *Handler) ChatRoutes() http.Handler {
	r := chi.NewRouter()
	r.Get("/preferences", h.GetChatPreferences)
	r.Put("/preferences", h.PutChatPreferences)
	r.Get("/sessions", h.ListChatSessions)
	r.Post("/sessions", h.CreateChatSession)
	r.Get("/sessions/{id}/messages", h.GetChatMessages)
	r.Delete("/sessions/{id}", h.DeleteChatSession)
	r.Post("/sessions/{id}/send", h.SendChatMessage)
	r.Post("/sessions/{id}/confirm", h.ConfirmChatToolCall)
	r.Put("/sessions/{id}/write-trust", h.PutChatSessionWriteTrust)
	r.Get("/write-trust", h.GetChatWriteTrust)
	r.Put("/write-trust", h.PutChatWriteTrust)
	r.Delete("/write-trust/models/{identity_hash}", h.DeleteChatWriteTrustModel)
	return r
}

// GetChatPreferences handles GET /api/v1/chat/preferences.
func (h *Handler) GetChatPreferences(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, "chat:preferences", 60) {
		return
	}

	prefs, err := h.DB.GetChatPrefs(r.Context(), userID)
	if err != nil {
		slog.Error("get chat preferences failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get chat preferences", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, chatPreferencesResponse{
		ChatExposeDocumentExtractedData: prefs.ExposeDocumentExtractedData,
		ChatWriteToolsEnabled:           prefs.ChatWriteToolsEnabled,
		ChatAllowedWriteTools:           prefs.ChatAllowedWriteTools,
	})
}

// PutChatPreferences handles PUT /api/v1/chat/preferences.
func (h *Handler) PutChatPreferences(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, "chat:preferences", 60) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req updateChatPreferencesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	allowedTools, err := validateChatAllowedWriteTools(req.ChatAllowedWriteTools)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	if req.ChatExposeDocumentExtractedData {
		if reason := h.featureNotAvailableReasonWithContext(r.Context(), capabilities.KeyDocumentML); reason != "" {
			writeFeatureUnavailable(w, r, capabilities.KeyDocumentML, reason)
			return
		}
	}
	if req.ChatWriteToolsEnabled {
		if reason := h.featureNotAvailableReasonWithContext(r.Context(), capabilities.KeyAIAgent); reason != "" {
			writeFeatureUnavailable(w, r, capabilities.KeyAIAgent, reason)
			return
		}
	}

	prefs, err := h.DB.UpsertChatPrefs(r.Context(), userID, database.ChatUserPreferences{
		ExposeDocumentExtractedData: req.ChatExposeDocumentExtractedData,
		ChatWriteToolsEnabled:       req.ChatWriteToolsEnabled,
		ChatAllowedWriteTools:       allowedTools,
	})
	if err != nil {
		slog.Error("put chat preferences failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update chat preferences", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, chatPreferencesResponse{
		ChatExposeDocumentExtractedData: prefs.ExposeDocumentExtractedData,
		ChatWriteToolsEnabled:           prefs.ChatWriteToolsEnabled,
		ChatAllowedWriteTools:           prefs.ChatAllowedWriteTools,
	})
}

func validateChatAllowedWriteTools(names []string) ([]string, error) {
	if len(names) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("chat_allowed_write_tools contains an empty tool name")
		}
		if !chatWriteToolCatalog[name] {
			return nil, fmt.Errorf("unknown or unsafe chat write tool: %s", name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

// ListChatSessions handles GET /api/v1/chat/sessions
func (h *Handler) ListChatSessions(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	sessions, err := h.DB.ListSessions(r.Context(), userID)
	if err != nil {
		slog.Error("list chat sessions failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list sessions", r.URL.Path)
		return
	}

	if sessions == nil {
		sessions = []*model.ChatSession{}
	}
	httputil.WriteJSON(w, http.StatusOK, sessions)
}

// CreateChatSession handles POST /api/v1/chat/sessions
func (h *Handler) CreateChatSession(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	session, err := h.DB.CreateSession(r.Context(), userID)
	if err != nil {
		slog.Error("create chat session failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create session", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, session)
}

// GetChatMessages handles GET /api/v1/chat/sessions/{id}/messages
func (h *Handler) GetChatMessages(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	sessionID := chi.URLParam(r, "id")

	// Verify ownership
	if _, err := h.DB.GetSession(r.Context(), sessionID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "session not found", r.URL.Path)
		return
	}

	messages, err := h.DB.GetRecentMessages(r.Context(), sessionID, 200)
	if err != nil {
		slog.Error("get chat messages failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get messages", r.URL.Path)
		return
	}

	if messages == nil {
		messages = []*model.ChatMessage{}
	}
	for _, m := range messages {
		if m != nil {
			m.ToolCalls = clientToolCalls(m.ToolCalls)
		}
	}
	httputil.WriteJSON(w, http.StatusOK, messages)
}

// DeleteChatSession handles DELETE /api/v1/chat/sessions/{id}
func (h *Handler) DeleteChatSession(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	sessionID := chi.URLParam(r, "id")

	if err := h.DB.DeleteSession(r.Context(), sessionID, userID); err != nil {
		slog.Error("delete chat session failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete session", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// SendChatMessage handles POST /api/v1/chat/sessions/{id}/send
// It persists the user message, streams the ML response via SSE, and
// persists the assistant reply when done.
func (h *Handler) SendChatMessage(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Rate limit: 10 messages per minute per user
	if !h.enforceChatRateLimit(w, r, userID, "chat:send", 10) {
		return
	}

	sessionID := chi.URLParam(r, "id")

	// Verify session ownership
	if _, err := h.DB.GetSession(r.Context(), sessionID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "session not found", r.URL.Path)
		return
	}

	// Allow up to 64 KiB so 4000 runes still fit even with multi-byte UTF-8 or
	// \uXXXX JSON escaping (up to 12 bytes per rune for surrogate pairs).
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)

	var req struct {
		MessageID string `json:"message_id"`
		Message   string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Request Entity Too Large", "request body too large", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.Message == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "message is required", r.URL.Path)
		return
	}
	if utf8.RuneCountInString(req.Message) > 4000 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "message too long (max 4000 chars)", r.URL.Path)
		return
	}
	if req.MessageID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "message_id is required", r.URL.Path)
		return
	}

	// Persist user message
	userMsg := &model.ChatMessage{
		SessionID: sessionID,
		Role:      "user",
		Content:   req.Message,
	}
	if _, err := h.DB.CreateMessage(r.Context(), userMsg); err != nil {
		slog.Error("persist user chat message failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to persist message", r.URL.Path)
		return
	}

	// Load recent history (newest window; agent trims to profile.HistoryMessages)
	history, err := h.DB.GetRecentMessages(r.Context(), sessionID, 101)
	if err != nil {
		slog.Warn("load chat history failed, continuing without history", "error", err)
	}

	if h.Agent == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Unavailable", "chat agent is not configured", r.URL.Path)
		return
	}

	// Build history slice for the agent, excluding only the just-added user message.
	historyPayload := chatHistoryPayload(history, req.Message)
	previousTools := previousTurnTools(history)
	locale := h.chatUserLocale(r.Context(), userID)

	// SSE response setup
	flusher, ok := w.(http.Flusher)
	if !ok {
		httputil.WriteError(w, http.StatusInternalServerError, "Error", "streaming not supported", r.URL.Path)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		slog.Warn("disable chat stream write deadline failed", "error", err)
	}

	baseSink := agent.NewHTTPSSESink(w, flusher)
	sink := &chatPersistSink{SSESink: baseSink}
	heartbeatDone := make(chan struct{})
	heartbeatStopped := make(chan struct{})
	var stopHeartbeatOnce sync.Once
	stopHeartbeat := func() {
		stopHeartbeatOnce.Do(func() {
			close(heartbeatDone)
			<-heartbeatStopped
		})
	}
	defer stopHeartbeat()
	go func() {
		defer close(heartbeatStopped)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		startedAt := time.Now()
		progressSent := false
		for {
			select {
			case <-ticker.C:
				_ = sink.WriteRaw(": ping\n\n")
				if !progressSent && time.Since(startedAt) >= 45*time.Second {
					progressSent = true
					_ = sink.Send(agent.SSEEvent{
						Type:  agent.EventProgress,
						ID:    req.MessageID,
						Step:  agent.CodeModelWait,
						Code:  agent.CodeModelWait,
						Delta: agent.ModelWaitText,
					})
				}
			case <-heartbeatDone:
				return
			case <-r.Context().Done():
				return
			}
		}
	}()
	streamErr := h.Agent.Stream(r.Context(), agent.ChatRequest{
		UserID:    userID,
		SessionID: sessionID,
		MessageID: req.MessageID,
		Message:   req.Message,
		History:   historyPayload,
		IsAdmin:   middleware.GetIsAdmin(r.Context()),

		PreviousTurnTools: previousTools,
		Locale:            locale,
	}, sink)

	// Join the heartbeat goroutine BEFORE fallback error emission, snapshot, or
	// persistence so no goroutine can write to ResponseWriter or chatPersistSink.
	stopHeartbeat()

	if streamErr != nil {
		if r.Context().Err() != nil {
			slog.Info("agent chat stream canceled", "error", streamErr)
		} else {
			slog.Error("agent chat stream failed", "error", streamErr)
			doneSent, errorSent := sink.streamTerminated()
			if !doneSent && !errorSent {
				_ = sink.Send(agent.ChatErrorFor(streamErr).Event(req.MessageID))
			}
		}
	}

	// Persist assistant reply (including structured tool calls, metadata, and error marker).
	snap := sink.snapshot()
	if snap.content != "" || len(snap.toolCalls) > 0 || len(snap.confirmations) > 0 || snap.isError {
		var toolCallsJSON, sourcesJSON, metadataJSON []byte
		if len(snap.toolCalls) > 0 {
			toolCallsJSON, _ = json.Marshal(snap.toolCalls)
		}
		if len(snap.sources) > 0 {
			sourcesJSON, _ = json.Marshal(snap.sources)
		}
		metadataJSON = snap.metadataJSON()
		assistantMsg := &model.ChatMessage{
			SessionID: sessionID,
			Role:      "assistant",
			Content:   snap.content,
			ToolCalls: toolCallsJSON,
			Sources:   sourcesJSON,
			Metadata:  metadataJSON,
			IsError:   snap.isError,
		}
		persistCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := h.DB.CreateMessage(persistCtx, assistantMsg); err != nil {
			slog.Warn("persist assistant chat message failed", "error", err)
		}
	}
}

type persistedToolCall struct {
	ID     string          `json:"id,omitempty"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args,omitempty"`
	Result string          `json:"result,omitempty"`
	// Step numbers the turn's steps with tool calls from 1; calls stored
	// before steps were recorded have none and are never replayed.
	Step int `json:"step,omitempty"`
	// ModelArgs and ModelResult are what the model sent and saw (result
	// condensed to at most 4096 runes). They are replayed in later turns and
	// are removed from the messages API (see clientToolCalls).
	ModelArgs   json.RawMessage `json:"model_args,omitempty"`
	ModelResult string          `json:"model_result,omitempty"`
	// NotExecuted marks a call that never reached the tool runtime (see
	// agent.SSEEvent.NotExecuted); the write-trust check skips it. Removed
	// from the messages API like the replay fields.
	NotExecuted bool `json:"not_executed,omitempty"`
}

type persistedLoadedTools struct {
	Names           []string          `json:"names"`
	Reason          string            `json:"reason,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	PreselectedFrom map[string]string `json:"preselected_from,omitempty"`
	Evicted         []string          `json:"evicted,omitempty"`
}

type persistedConfirmation struct {
	ToolCallID string `json:"tool_call_id"`
	Tool       string `json:"tool"`
	Summary    string `json:"summary"`
	// SummaryParams are the parameters of the translated summary; Summary is
	// the English fallback for confirmations stored without them.
	SummaryParams map[string]any `json:"summary_params,omitempty"`
	Preview       any            `json:"preview,omitempty"`
	ExpiresAtISO  string         `json:"expires_at_iso,omitempty"`
	Status        string         `json:"status"` // confirmed, declined, expired
	Reason        string         `json:"reason,omitempty"`
	// Source is set for writes confirmed without a click (auto_single,
	// auto_all, auto_session); user confirmations leave it empty.
	Source string `json:"source,omitempty"`
}

type persistedChatMetadata struct {
	LoadedTools   *persistedLoadedTools   `json:"loaded_tools,omitempty"`
	Confirmations []persistedConfirmation `json:"confirmations,omitempty"`
	Usage         *agent.TokenUsage       `json:"usage,omitempty"`
	ContextUsage  *agent.TokenUsage       `json:"context_usage,omitempty"`
	Hops          int                     `json:"hops,omitempty"`
	// StopReason is the stop_reason of chat.done (completed or hop_limit).
	StopReason    string `json:"stop_reason,omitempty"`
	ContextWindow int    `json:"context_window,omitempty"`
	// Code and Params are the code of a chat.error or chat.user_question
	// message; the history view renders the message from them.
	Code   string         `json:"code,omitempty"`
	Params map[string]any `json:"params,omitempty"`
	// CodeText is the English fallback text of the code, appended to the
	// content; the view replaces only this tail, so a partial answer streamed
	// before an error or a question stays.
	CodeText string `json:"code_text,omitempty"`
}

type chatPersistSnapshot struct {
	content       string
	toolCalls     []persistedToolCall
	sources       []string
	loadedTools   *persistedLoadedTools
	confirmations []persistedConfirmation
	usage         *agent.TokenUsage
	contextUsage  *agent.TokenUsage
	hops          int
	stopReason    string
	contextWindow int
	isError       bool
	code          string
	params        map[string]any
	codeText      string
}

// metadataJSON returns the value of chat_messages.metadata, or nil when the
// turn has no metadata.
func (snap chatPersistSnapshot) metadataJSON() []byte {
	meta := persistedChatMetadata{
		LoadedTools:   snap.loadedTools,
		Confirmations: snap.confirmations,
		Usage:         snap.usage,
		ContextUsage:  snap.contextUsage,
		Hops:          snap.hops,
		StopReason:    snap.stopReason,
		ContextWindow: snap.contextWindow,
		Code:          snap.code,
		Params:        snap.params,
		CodeText:      snap.codeText,
	}
	if meta.LoadedTools == nil && len(meta.Confirmations) == 0 && meta.Usage == nil && meta.ContextUsage == nil && meta.Hops == 0 && meta.StopReason == "" && meta.ContextWindow == 0 && meta.Code == "" {
		return nil
	}
	raw, _ := json.Marshal(meta)
	return raw
}

type chatPersistSink struct {
	agent.SSESink
	mu               sync.Mutex
	assistantContent strings.Builder
	toolCalls        []persistedToolCall
	sources          []string
	loadedTools      *persistedLoadedTools
	confirmations    []persistedConfirmation
	usage            *agent.TokenUsage
	contextUsage     *agent.TokenUsage
	hops             int
	stopReason       string
	contextWindow    int
	doneSent         bool
	errorSent        bool
	isError          bool
	code             string
	params           map[string]any
	codeText         string
}

func (s *chatPersistSink) streamTerminated() (doneSent, errorSent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doneSent, s.errorSent
}

func (s *chatPersistSink) snapshot() chatPersistSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	toolCalls := make([]persistedToolCall, len(s.toolCalls))
	copy(toolCalls, s.toolCalls)

	confirmations := make([]persistedConfirmation, len(s.confirmations))
	for i, c := range s.confirmations {
		if c.Status == "pending" || c.Status == "" {
			c.Status = "declined"
			if c.Reason == "" {
				c.Reason = "cancelled"
			}
		}
		confirmations[i] = c
	}

	var loaded *persistedLoadedTools
	if s.loadedTools != nil {
		cp := *s.loadedTools
		cp.Names = append([]string(nil), s.loadedTools.Names...)
		cp.PreselectedFrom = maps.Clone(s.loadedTools.PreselectedFrom)
		cp.Evicted = append([]string(nil), s.loadedTools.Evicted...)
		loaded = &cp
	}
	var usageCopy, ctxUsageCopy *agent.TokenUsage
	if s.usage != nil {
		cp := *s.usage
		usageCopy = &cp
	}
	if s.contextUsage != nil {
		cp := *s.contextUsage
		ctxUsageCopy = &cp
	}

	return chatPersistSnapshot{
		content:       s.assistantContent.String(),
		toolCalls:     toolCalls,
		sources:       append([]string(nil), s.sources...),
		loadedTools:   loaded,
		confirmations: confirmations,
		usage:         usageCopy,
		contextUsage:  ctxUsageCopy,
		hops:          s.hops,
		stopReason:    s.stopReason,
		contextWindow: s.contextWindow,
		isError:       s.isError,
		code:          s.code,
		params:        maps.Clone(s.params),
		codeText:      s.codeText,
	}
}

// upsertConfirmation replaces the confirmation with the same tool call ID or
// appends entry. Callers hold s.mu.
func (s *chatPersistSink) upsertConfirmation(entry persistedConfirmation) {
	for i := range s.confirmations {
		if s.confirmations[i].ToolCallID == entry.ToolCallID && entry.ToolCallID != "" {
			s.confirmations[i] = entry
			return
		}
	}
	s.confirmations = append(s.confirmations, entry)
}

func (s *chatPersistSink) Send(event agent.SSEEvent) error {
	s.mu.Lock()
	switch event.Type {
	case agent.EventChunk:
		if event.Delta != "" {
			s.assistantContent.WriteString(event.Delta)
		}
	case agent.EventToolsLoaded:
		s.loadedTools = &persistedLoadedTools{
			Names:           append([]string(nil), event.Tools...),
			Reason:          event.Reason,
			Mode:            event.Mode,
			PreselectedFrom: maps.Clone(event.PreselectedFrom),
			Evicted:         append([]string(nil), event.Evicted...),
		}
	case agent.EventToolCall:
		var argsCopy json.RawMessage
		if len(event.Args) > 0 {
			argsCopy = append(json.RawMessage(nil), event.Args...)
		}
		s.toolCalls = append(s.toolCalls, persistedToolCall{
			ID:        event.ToolCallID,
			Tool:      event.Tool,
			Args:      argsCopy,
			Step:      event.ToolStep,
			ModelArgs: append(json.RawMessage(nil), event.ModelArgs...),
		})
	case agent.EventToolResult:
		summary := sanitizePersistedToolSummary(event.Summary)
		modelResult := ""
		if event.ModelResult != "" {
			modelResult = sanitizePersistedToolSummary(event.ModelResult)
		}
		updated := false
		if event.ToolCallID != "" {
			for i := len(s.toolCalls) - 1; i >= 0; i-- {
				if s.toolCalls[i].ID == event.ToolCallID {
					// A not-executed result only completes its own call event;
					// it never relabels a call that has a result (a reused
					// call ID), which is stored as a new entry instead.
					if event.NotExecuted && (s.toolCalls[i].Tool != event.Tool || s.toolCalls[i].Result != "") {
						break
					}
					s.toolCalls[i].Result = summary
					s.toolCalls[i].ModelResult = modelResult
					s.toolCalls[i].NotExecuted = event.NotExecuted
					updated = true
					break
				}
			}
		} else {
			// Matched by name only, the call cannot be tied to this result
			// for sure, so it is never marked as not executed.
			for i := len(s.toolCalls) - 1; i >= 0; i-- {
				if s.toolCalls[i].Tool == event.Tool && s.toolCalls[i].Result == "" {
					s.toolCalls[i].Result = summary
					s.toolCalls[i].ModelResult = modelResult
					updated = true
					break
				}
			}
		}
		if !updated {
			// Upsert for unplanned tool calls that emit EventToolResult without prior EventToolCall.
			s.toolCalls = append(s.toolCalls, persistedToolCall{
				ID:          event.ToolCallID,
				Tool:        event.Tool,
				Result:      summary,
				Step:        event.ToolStep,
				ModelArgs:   append(json.RawMessage(nil), event.ModelArgs...),
				ModelResult: modelResult,
				NotExecuted: event.NotExecuted,
			})
		}
	case agent.EventToolConfirmRequest:
		expiresISO := ""
		if event.ExpiresAt != nil && !event.ExpiresAt.IsZero() {
			expiresISO = event.ExpiresAt.UTC().Format(time.RFC3339)
		}
		s.upsertConfirmation(persistedConfirmation{
			ToolCallID:    event.ToolCallID,
			Tool:          event.Tool,
			Summary:       event.Summary,
			SummaryParams: event.SummaryParams,
			Preview:       event.Preview,
			ExpiresAtISO:  expiresISO,
			Status:        "pending",
		})
	case agent.EventToolAutoConfirmed:
		s.upsertConfirmation(persistedConfirmation{
			ToolCallID:    event.ToolCallID,
			Tool:          event.Tool,
			Summary:       event.Summary,
			SummaryParams: event.SummaryParams,
			Preview:       event.Preview,
			Status:        "confirmed",
			Source:        event.ConfirmationSource,
		})
	case agent.EventToolConfirmed:
		updated := false
		for i := len(s.confirmations) - 1; i >= 0; i-- {
			if s.confirmations[i].ToolCallID == event.ToolCallID && event.ToolCallID != "" {
				s.confirmations[i].Status = "confirmed"
				s.confirmations[i].Reason = ""
				updated = true
				break
			}
		}
		if !updated && (event.ToolCallID != "" || event.Tool != "") {
			s.confirmations = append(s.confirmations, persistedConfirmation{
				ToolCallID: event.ToolCallID,
				Tool:       event.Tool,
				Status:     "confirmed",
			})
		}
	case agent.EventToolDeclined:
		status := "declined"
		if event.Reason == "timeout" {
			status = "expired"
		}
		updated := false
		for i := len(s.confirmations) - 1; i >= 0; i-- {
			if s.confirmations[i].ToolCallID == event.ToolCallID && event.ToolCallID != "" {
				s.confirmations[i].Status = status
				s.confirmations[i].Reason = event.Reason
				updated = true
				break
			}
		}
		if !updated && (event.ToolCallID != "" || event.Tool != "") {
			s.confirmations = append(s.confirmations, persistedConfirmation{
				ToolCallID: event.ToolCallID,
				Tool:       event.Tool,
				Status:     status,
				Reason:     event.Reason,
			})
		}
	case agent.EventUserQuestion:
		q := strings.TrimSpace(event.Question)
		if q != "" {
			if s.assistantContent.Len() > 0 {
				s.assistantContent.WriteString("\n\n")
			}
			s.assistantContent.WriteString(q)
		}
		if event.Code != "" {
			s.code = event.Code
			s.params = maps.Clone(event.Params)
			s.codeText = q
		}
	case agent.EventDone:
		s.doneSent = true
		s.sources = append([]string(nil), event.Sources...)
		s.hops = event.Hops
		s.stopReason = event.StopReason
		s.contextWindow = event.ContextWindow
		if event.Usage != nil {
			cp := *event.Usage
			s.usage = &cp
		}
		if event.ContextUsage != nil {
			cp := *event.ContextUsage
			s.contextUsage = &cp
		}
	case agent.EventError:
		s.errorSent = true
		s.isError = true
		errText := strings.TrimSpace(event.Error)
		if errText != "" {
			if s.assistantContent.Len() > 0 {
				s.assistantContent.WriteString("\n\n")
			}
			s.assistantContent.WriteString(errText)
		}
		if event.Code != "" {
			s.code = event.Code
			s.params = maps.Clone(event.Params)
			s.codeText = errText
		}
	}
	s.mu.Unlock()

	return s.SSESink.Send(event)
}

func truncatePersistRunes(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	count := 0
	for idx := range value {
		if count == max {
			return value[:idx]
		}
		count++
	}
	return value
}

func sanitizePersistedToolSummary(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "Error:") {
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "sqlstate"),
			strings.Contains(lower, "pgx"),
			strings.Contains(lower, "dial tcp"),
			strings.Contains(lower, "connection refused"),
			strings.Contains(lower, "pq:"),
			strings.Contains(lower, "stack"):
			return "Error: tool execution failed"
		}
	}
	return truncatePersistRunes(value, 4096)
}

// chatUserLocale returns the user's interface language for the chat prompt,
// or "" when it cannot be read; the chat then works without it.
func (h *Handler) chatUserLocale(ctx context.Context, userID string) string {
	user, err := h.DB.GetUserByID(ctx, userID)
	if err != nil || user == nil {
		slog.Debug("chat: user locale unavailable", "error", err)
		return ""
	}
	if !model.IsSupportedUserLocale(user.Locale) {
		return ""
	}
	return user.Locale
}

// previousTurnTools returns the tools called in the most recent assistant turn
// of the session, in call order and without duplicates. The agent preloads
// them so follow-up requests reach the same tools in any language.
func previousTurnTools(history []*model.ChatMessage) []string {
	for idx := len(history) - 1; idx >= 0; idx-- {
		m := history[idx]
		if m == nil || m.Role != "assistant" {
			continue
		}
		var calls []persistedToolCall
		if len(m.ToolCalls) > 0 {
			if err := json.Unmarshal(m.ToolCalls, &calls); err != nil {
				return nil
			}
		}
		out := []string{}
		for _, call := range calls {
			if call.Tool != "" && !slices.Contains(out, call.Tool) {
				out = append(out, call.Tool)
			}
		}
		return out
	}
	return nil
}

func chatHistoryPayload(history []*model.ChatMessage, currentMessage string) []agent.ChatHistoryMessage {
	historyPayload := make([]agent.ChatHistoryMessage, 0, len(history))
	last := len(history) - 1
	for idx, m := range history {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if idx == last && m.Role == "user" && m.Content == currentMessage {
			continue
		}
		if m.IsError {
			continue
		}
		trimmed := strings.TrimSpace(m.Content)
		if trimmed == "" {
			continue
		}
		// Skip legacy error rows persisted before the is_error column existed.
		if m.Role == "assistant" && strings.HasPrefix(trimmed, "(Fehler)") {
			continue
		}
		item := agent.ChatHistoryMessage{Role: m.Role, Content: m.Content}
		if m.Role == "assistant" {
			item.ToolSteps = historyToolSteps(m.ToolCalls)
			item.ToolCalls = historyToolCalls(m.ToolCalls)
		}
		historyPayload = append(historyPayload, item)
	}
	return historyPayload
}

// historyToolCalls returns every stored tool call of an assistant message,
// with or without a step, by name and public arguments. Unreadable stored
// calls yield an unknown tool, which the agent treats as third-party text.
func historyToolCalls(raw json.RawMessage) []agent.HistoryToolCall {
	if len(raw) == 0 {
		return nil
	}
	var calls []persistedToolCall
	if err := json.Unmarshal(raw, &calls); err != nil {
		return []agent.HistoryToolCall{{Tool: unreadableHistoryTool}}
	}
	out := make([]agent.HistoryToolCall, 0, len(calls))
	for _, call := range calls {
		args := call.ModelArgs
		if len(args) == 0 {
			args = call.Args
		}
		out = append(out, agent.HistoryToolCall{Tool: call.Tool, Args: args, NotExecuted: call.NotExecuted})
	}
	return out
}

// unreadableHistoryTool names stored tool calls that cannot be decoded.
const unreadableHistoryTool = "unreadable_stored_tool_call"

// historyToolSteps groups the stored tool calls of an assistant message by
// step for replay. Calls without a step number are left out; the agent drops
// steps with a call that has no model result.
func historyToolSteps(raw json.RawMessage) [][]agent.HistoryToolCall {
	if len(raw) == 0 {
		return nil
	}
	var calls []persistedToolCall
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil
	}
	byStep := map[int][]agent.HistoryToolCall{}
	steps := []int{}
	for _, call := range calls {
		if call.Step <= 0 || call.Tool == "" {
			continue
		}
		if _, seen := byStep[call.Step]; !seen {
			steps = append(steps, call.Step)
		}
		byStep[call.Step] = append(byStep[call.Step], agent.HistoryToolCall{Tool: call.Tool, Args: call.ModelArgs, Result: call.ModelResult, NotExecuted: call.NotExecuted})
	}
	slices.Sort(steps)
	out := make([][]agent.HistoryToolCall, 0, len(steps))
	for _, step := range steps {
		out = append(out, byStep[step])
	}
	return out
}

// clientToolCalls removes the fields kept only for replay and the
// write-trust check (model_args, model_result, step, not_executed) from
// stored tool calls before they are sent to the browser.
func clientToolCalls(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var calls []persistedToolCall
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil
	}
	for i := range calls {
		calls[i].Step = 0
		calls[i].ModelArgs = nil
		calls[i].ModelResult = ""
		calls[i].NotExecuted = false
	}
	out, err := json.Marshal(calls)
	if err != nil {
		return nil
	}
	return out
}

type confirmChatToolCallRequest struct {
	ToolCallID    string          `json:"tool_call_id"`
	Confirmed     bool            `json:"confirmed"`
	ArgsOverrides json.RawMessage `json:"args_overrides,omitempty"`
}

func (h *Handler) ConfirmChatToolCall(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, "chat:confirm", 30) {
		return
	}
	sessionID := chi.URLParam(r, "id")
	if _, err := h.DB.GetSession(r.Context(), sessionID, userID); err != nil {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "session not available", r.URL.Path)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var req confirmChatToolCallRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if strings.TrimSpace(req.ToolCallID) == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "tool_call_id is required", r.URL.Path)
		return
	}
	if h.Confirm == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "confirmation not found", r.URL.Path)
		return
	}
	if len(req.ArgsOverrides) > 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "args_overrides is not supported", r.URL.Path)
		return
	}
	if !h.Confirm.ResolveForUser(r.Context(), userID, sessionID, req.ToolCallID, agent.ConfirmResponse{
		Confirmed: req.Confirmed,
		Source:    "user",
	}) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "confirmation not found", r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mustJSON marshals v to JSON, returning "{}" on error.
func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
