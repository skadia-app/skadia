package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Inactive reasons of the write-trust settings, in addition to
// agent.AutoConfirmModelNotTrusted, agent.AutoConfirmInstanceLimit and
// agent.AutoConfirmForeignContent.
const writeTrustModelUnavailable = "model_unavailable"

// Machine error codes of the write-trust endpoints.
const (
	writeTrustErrInstanceLimit      = "chat_write_trust.instance_limit"
	writeTrustErrModelUnavailable   = "chat_write_trust.model_unavailable"
	writeTrustErrConfirmationNeeded = "chat_write_trust.auto_all_confirmation_required"
	writeTrustErrModelChanged       = "chat_write_trust.model_changed"
	writeTrustErrHashRequired       = "chat_write_trust.expected_identity_hash_required"
)

// Rate-limit buckets of the write-trust endpoints: reads and changes count
// separately, so polling the settings never blocks a change.
const (
	writeTrustReadBucket  = "chat:write_trust:read"
	writeTrustWriteBucket = "chat:write_trust:write"
)

const writeTrustBodyLimit = 4096

type chatWriteTrustModel struct {
	IdentityHash string    `json:"identity_hash"`
	ModelLabel   string    `json:"model_label"`
	Level        string    `json:"level"`
	Active       bool      `json:"active"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type chatWriteTrustSession struct {
	SessionID         string `json:"session_id"`
	AutoConfirmSingle bool   `json:"auto_confirm_single"`
	ForeignContent    bool   `json:"foreign_content"`
}

type chatWriteTrustResponse struct {
	ActiveModelLabel   *string                `json:"active_model_label"`
	ActiveIdentityHash *string                `json:"active_identity_hash"`
	Level              string                 `json:"level"`
	EffectiveLevel     string                 `json:"effective_level"`
	InactiveReason     *string                `json:"inactive_reason"`
	MaxLevel           string                 `json:"max_level"`
	AutoAllAvailable   bool                   `json:"auto_all_available"`
	Session            *chatWriteTrustSession `json:"session,omitempty"`
	Models             []chatWriteTrustModel  `json:"models"`
}

type putChatWriteTrustRequest struct {
	Level string `json:"level"`
	// ConfirmAutoAll must be true to select auto_all.
	ConfirmAutoAll bool `json:"confirm_auto_all"`
	// ExpectedIdentityHash names the model the client showed; required for
	// auto_single and auto_all, optional for ask. See
	// requireExpectedActiveModel.
	ExpectedIdentityHash *string `json:"expected_identity_hash"`
}

type putChatSessionWriteTrustRequest struct {
	AutoConfirmSingle *bool `json:"auto_confirm_single"`
	// ExpectedIdentityHash names the model the client showed; required when
	// auto_confirm_single is true, not used when it is false. See
	// requireExpectedActiveModel.
	ExpectedIdentityHash *string `json:"expected_identity_hash"`
}

type adminWriteTrustLimitResponse struct {
	MaxAutoConfirmLevel string `json:"max_auto_confirm_level"`
	DefaultLevel        string `json:"default_level"`
}

type putAdminWriteTrustLimitRequest struct {
	MaxAutoConfirmLevel string `json:"max_auto_confirm_level"`
}

func (h *Handler) writeTrustStore() agent.TrustStore {
	if h.WriteTrust != nil {
		return h.WriteTrust
	}
	return agent.NewPostgresTrustStore(h.DB)
}

// activeChatModel returns the identity of the user's current tool model,
// resolved like the agent resolves it for a turn.
func (h *Handler) activeChatModel(ctx context.Context, userID string) (agent.ModelIdentity, bool) {
	if h.LLMResolver == nil {
		return agent.ModelIdentity{}, false
	}
	cfg, err := h.LLMResolver.Resolve(ctx, userID, model.LLMRoleToolAgent)
	if err != nil {
		return agent.ModelIdentity{}, false
	}
	// ModelIdentityFor rejects an empty model name or API host.
	identity, err := agent.ModelIdentityFor(cfg)
	if err != nil {
		return agent.ModelIdentity{}, false
	}
	return identity, true
}

// writeTrustKnown carries values a change handler already read in this
// request, so that the response it returns does not read them again. A nil
// field is read by writeTrustState.
type writeTrustKnown struct {
	capLevel *agent.TrustLevel
	// identity is the resolved active tool model.
	identity *agent.ModelIdentity
}

// writeTrustState builds the settings response. sessionID is optional; with
// it the session grant and the foreign-content mark of that session count.
func (h *Handler) writeTrustState(ctx context.Context, userID, sessionID string, known writeTrustKnown) (chatWriteTrustResponse, error) {
	store := h.writeTrustStore()
	var capLevel agent.TrustLevel
	if known.capLevel != nil {
		capLevel = *known.capLevel
	} else {
		level, err := store.MaxAutoConfirmLevel(ctx)
		if err != nil {
			return chatWriteTrustResponse{}, err
		}
		capLevel = level
	}
	rows, err := store.ListModelLevels(ctx, userID)
	if err != nil {
		return chatWriteTrustResponse{}, err
	}
	var session *agent.SessionTrustState
	if sessionID != "" {
		state, err := store.SessionState(ctx, userID, sessionID)
		if err != nil {
			return chatWriteTrustResponse{}, err
		}
		session = &state
	}
	var (
		identity agent.ModelIdentity
		hasModel bool
	)
	if known.identity != nil {
		identity, hasModel = *known.identity, true
	} else {
		identity, hasModel = h.activeChatModel(ctx, userID)
	}

	resp := chatWriteTrustResponse{
		Level:            string(agent.TrustAsk),
		EffectiveLevel:   string(agent.TrustAsk),
		MaxLevel:         string(capLevel),
		AutoAllAvailable: capLevel == agent.TrustAutoAll,
		Models:           make([]chatWriteTrustModel, 0, len(rows)),
	}
	modelLevel := agent.TrustAsk
	for _, row := range rows {
		active := hasModel && row.IdentityHash == identity.Hash
		if active {
			modelLevel = row.Level
		}
		resp.Models = append(resp.Models, chatWriteTrustModel{
			IdentityHash: row.IdentityHash,
			ModelLabel:   row.ModelLabel,
			Level:        string(row.Level),
			Active:       active,
			CreatedAt:    row.CreatedAt,
			UpdatedAt:    row.UpdatedAt,
		})
	}
	if session != nil {
		resp.Session = &chatWriteTrustSession{
			SessionID:         sessionID,
			AutoConfirmSingle: hasModel && session.AutoConfirmIdentity == identity.Hash,
			ForeignContent:    session.ForeignContentSeenAt != nil,
		}
	}

	reason := writeTrustModelUnavailable
	if hasModel {
		label, hash := identity.Label, identity.Hash
		resp.ActiveModelLabel, resp.ActiveIdentityHash = &label, &hash
		resp.Level = string(modelLevel)
		grant := resp.Session != nil && resp.Session.AutoConfirmSingle
		effective, _, why := agent.EffectiveTrustLevel(modelLevel, grant, capLevel)
		reason = why
		if reason == "" && agent.MinTrustLevel(modelLevel, capLevel) != modelLevel {
			// A stored level above the cap runs at the cap.
			reason = agent.AutoConfirmInstanceLimit
		}
		if effective != agent.TrustAsk && resp.Session != nil && resp.Session.ForeignContent {
			effective, reason = agent.TrustAsk, agent.AutoConfirmForeignContent
		}
		resp.EffectiveLevel = string(effective)
	}
	if reason != "" {
		resp.InactiveReason = &reason
	}
	return resp, nil
}

func (h *Handler) writeWriteTrustState(w http.ResponseWriter, r *http.Request, userID, sessionID string, known writeTrustKnown) {
	resp, err := h.writeTrustState(r.Context(), userID, sessionID, known)
	if errors.Is(err, agent.ErrTrustSessionNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "chat session not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("read chat write trust failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read write trust", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, resp)
}

// validExpectedIdentityHash reports whether an optional expected identity
// hash is absent or well-formed. If it is malformed, it writes the error.
func validExpectedIdentityHash(w http.ResponseWriter, r *http.Request, expected *string) bool {
	if expected == nil || agent.ValidIdentityHash(*expected) {
		return true
	}
	httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "expected_identity_hash must be 64 lowercase hex characters", r.URL.Path)
	return false
}

// requireExpectedActiveModel resolves the user's active tool model for a
// change of its trust. expected_identity_hash names the model the client
// showed, so that a change never applies to a model the user did not see;
// required is true for a change that grants trust; otherwise the hash is
// optional and checked when sent. On failure it writes the error and
// returns false:
// 400 chat_write_trust.expected_identity_hash_required for a missing
// required hash, 400 for a malformed one, 409
// chat_write_trust.model_unavailable without an active model, and 409
// chat_write_trust.model_changed (details.active_identity_hash) when the
// active model is another one.
func (h *Handler) requireExpectedActiveModel(w http.ResponseWriter, r *http.Request, userID string, expected *string, required bool) (agent.ModelIdentity, bool) {
	if expected == nil && required {
		httputil.WriteMachineError(w, http.StatusBadRequest, writeTrustErrHashRequired, "expected_identity_hash is required to grant write trust", nil)
		return agent.ModelIdentity{}, false
	}
	if !validExpectedIdentityHash(w, r, expected) {
		return agent.ModelIdentity{}, false
	}
	identity, hasModel := h.activeChatModel(r.Context(), userID)
	if !hasModel {
		httputil.WriteMachineError(w, http.StatusConflict, writeTrustErrModelUnavailable, "no chat model is configured", nil)
		return agent.ModelIdentity{}, false
	}
	if expected != nil && identity.Hash != *expected {
		httputil.WriteMachineError(w, http.StatusConflict, writeTrustErrModelChanged, "the active chat model has changed", map[string]any{"active_identity_hash": identity.Hash})
		return agent.ModelIdentity{}, false
	}
	return identity, true
}

// parseChatSessionID checks a session ID from the request. A malformed ID is
// a bad request; a well-formed ID of a missing or foreign session is
// reported as not found by the store call.
func parseChatSessionID(w http.ResponseWriter, r *http.Request, sessionID, field string) bool {
	if _, err := uuid.Parse(sessionID); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", field+" must be a UUID", r.URL.Path)
		return false
	}
	return true
}

// requireWithinTrustCap reads the instance cap and reports whether it allows
// level; it returns the cap it read. If the cap does not allow level, or
// cannot be read, it writes the error response.
func requireWithinTrustCap(w http.ResponseWriter, r *http.Request, store agent.TrustStore, level agent.TrustLevel, deniedMessage string) (agent.TrustLevel, bool) {
	capLevel, err := store.MaxAutoConfirmLevel(r.Context())
	if err != nil {
		slog.Error("read max auto-confirm level failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read the instance limit", r.URL.Path)
		return "", false
	}
	if agent.MinTrustLevel(level, capLevel) != level {
		httputil.WriteMachineError(w, http.StatusConflict, writeTrustErrInstanceLimit, deniedMessage, map[string]any{"max_level": string(capLevel)})
		return "", false
	}
	return capLevel, true
}

// GetChatWriteTrust handles GET /api/v1/chat/write-trust[?session_id=].
func (h *Handler) GetChatWriteTrust(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, writeTrustReadBucket, 60) {
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID != "" && !parseChatSessionID(w, r, sessionID, "session_id") {
		return
	}
	h.writeWriteTrustState(w, r, userID, sessionID, writeTrustKnown{})
}

// PutChatWriteTrust handles PUT /api/v1/chat/write-trust: it sets the level
// of the user's current tool model. ask removes the stored level; it only
// lowers trust, so expected_identity_hash is optional for it and required
// for auto_single and auto_all.
func (h *Handler) PutChatWriteTrust(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, writeTrustWriteBucket, 30) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, writeTrustBodyLimit)
	req, ok := httputil.DecodeJSON[putChatWriteTrustRequest](w, r)
	if !ok {
		return
	}
	level, valid := agent.ParseTrustLevel(strings.TrimSpace(req.Level))
	if !valid {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "level must be ask, auto_single or auto_all", r.URL.Path)
		return
	}
	if level == agent.TrustAutoAll && !req.ConfirmAutoAll {
		httputil.WriteMachineError(w, http.StatusBadRequest, writeTrustErrConfirmationNeeded, "auto_all requires confirm_auto_all", nil)
		return
	}
	identity, ok := h.requireExpectedActiveModel(w, r, userID, req.ExpectedIdentityHash, level != agent.TrustAsk)
	if !ok {
		return
	}
	known := writeTrustKnown{identity: &identity}
	store := h.writeTrustStore()
	if level != agent.TrustAsk {
		capLevel, ok := requireWithinTrustCap(w, r, store, level, "the instance does not allow this level")
		if !ok {
			return
		}
		known.capLevel = &capLevel
	}
	if err := store.SetModelLevel(r.Context(), userID, identity, level); err != nil {
		slog.Error("store chat write trust failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store write trust", r.URL.Path)
		return
	}
	h.writeWriteTrustState(w, r, userID, "", known)
}

// DeleteChatWriteTrustModel handles DELETE
// /api/v1/chat/write-trust/models/{identity_hash}.
func (h *Handler) DeleteChatWriteTrustModel(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, writeTrustWriteBucket, 30) {
		return
	}
	hash := chi.URLParam(r, "identity_hash")
	if !agent.ValidIdentityHash(hash) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "identity_hash must be 64 lowercase hex characters", r.URL.Path)
		return
	}
	if err := h.writeTrustStore().RemoveModelLevel(r.Context(), userID, hash); err != nil {
		slog.Error("remove chat write trust failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to remove write trust", r.URL.Path)
		return
	}
	h.writeWriteTrustState(w, r, userID, "", writeTrustKnown{})
}

// PutChatSessionWriteTrust handles PUT /api/v1/chat/sessions/{id}/write-trust:
// it grants (or clears) auto_single for this session and the user's current
// tool model. A grant needs expected_identity_hash; clearing needs neither
// the hash nor an active model.
func (h *Handler) PutChatSessionWriteTrust(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.enforceChatRateLimit(w, r, userID, writeTrustWriteBucket, 30) {
		return
	}
	sessionID := chi.URLParam(r, "id")
	if !parseChatSessionID(w, r, sessionID, "session id") {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, writeTrustBodyLimit)
	req, ok := httputil.DecodeJSON[putChatSessionWriteTrustRequest](w, r)
	if !ok {
		return
	}
	if req.AutoConfirmSingle == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "auto_confirm_single is required", r.URL.Path)
		return
	}
	grant := *req.AutoConfirmSingle
	store := h.writeTrustStore()
	var known writeTrustKnown
	grantHash := ""
	if grant {
		identity, ok := h.requireExpectedActiveModel(w, r, userID, req.ExpectedIdentityHash, true)
		if !ok {
			return
		}
		capLevel, ok := requireWithinTrustCap(w, r, store, agent.TrustAutoSingle, "the instance does not allow automatic confirmation")
		if !ok {
			return
		}
		known = writeTrustKnown{capLevel: &capLevel, identity: &identity}
		grantHash = identity.Hash
	} else if !validExpectedIdentityHash(w, r, req.ExpectedIdentityHash) {
		// Clearing ignores the model; a malformed field is still an error.
		return
	}
	err := store.SetSessionAutoConfirm(r.Context(), userID, sessionID, grantHash)
	if errors.Is(err, agent.ErrTrustSessionNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "chat session not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("store session write trust failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store session write trust", r.URL.Path)
		return
	}
	h.writeWriteTrustState(w, r, userID, sessionID, known)
}

// GetAdminChatWriteTrustLimit handles GET
// /api/v1/admin/llm-config/max-auto-confirm-level.
func (h *Handler) GetAdminChatWriteTrustLimit(w http.ResponseWriter, r *http.Request) {
	level, err := agent.NewPostgresTrustStore(h.DB).MaxAutoConfirmLevel(r.Context())
	if err != nil {
		slog.Error("read max auto-confirm level failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read the instance limit", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, adminWriteTrustLimitResponse{
		MaxAutoConfirmLevel: string(level),
		DefaultLevel:        string(agent.DefaultMaxAutoConfirmLevel),
	})
}

// PutAdminChatWriteTrustLimit handles PUT
// /api/v1/admin/llm-config/max-auto-confirm-level.
func (h *Handler) PutAdminChatWriteTrustLimit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, writeTrustBodyLimit)
	req, ok := httputil.DecodeJSON[putAdminWriteTrustLimitRequest](w, r)
	if !ok {
		return
	}
	level, valid := agent.ParseTrustLevel(strings.TrimSpace(req.MaxAutoConfirmLevel))
	if !valid {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max_auto_confirm_level must be ask, auto_single or auto_all", r.URL.Path)
		return
	}
	if err := agent.StoreMaxAutoConfirmLevel(r.Context(), h.DB, level, middleware.GetUserID(r.Context())); err != nil {
		slog.Error("store max auto-confirm level failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store the instance limit", r.URL.Path)
		return
	}
	h.GetAdminChatWriteTrustLimit(w, r)
}
