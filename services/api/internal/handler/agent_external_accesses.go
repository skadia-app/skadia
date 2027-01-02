package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// externalAccessResponse is an access of a program outside of Skadia. Status,
// prefix, expiry and last use are those of its current key.
type externalAccessResponse struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	ReadScopes []agent.ReadScope `json:"read_scopes"`
	// WriteScopes are the areas the program may change, always a part of
	// ReadScopes. An answer without them comes from an older process, which
	// stored no change of them.
	WriteScopes []agent.ReadScope `json:"write_scopes"`
	// Version names the state of name and rights. A request that sets
	// write_scopes has to send the version its user saw.
	Version      string     `json:"version"`
	Status       string     `json:"status"`
	KeyPrefix    string     `json:"key_prefix"`
	CreatedAt    time.Time  `json:"created_at"`
	KeyCreatedAt *time.Time `json:"key_created_at"`
	ExpiresAt    *time.Time `json:"expires_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

type externalAccessListResponse struct {
	Accesses       []externalAccessResponse `json:"accesses"`
	MaxAccesses    int                      `json:"max_accesses"`
	APIKeysEnabled bool                     `json:"api_keys_enabled"`
}

// externalAccessKeyResponse is the only answer that contains the key itself.
type externalAccessKeyResponse struct {
	Access externalAccessResponse `json:"access"`
	Key    string                 `json:"key"`
}

// externalAccessRequest covers all requests that change an external access. The
// raw fields tell a missing value from null: null is a key without an end.
type externalAccessRequest struct {
	Name              *string         `json:"name"`
	ReadScopes        *[]string       `json:"read_scopes"`
	ExpiresInDays     json.RawMessage `json:"expires_in_days"`
	WriteEnabled      json.RawMessage `json:"write_enabled"`
	AllowedWriteTools json.RawMessage `json:"allowed_write_tools"`
	WriteScopes       json.RawMessage `json:"write_scopes"`
	Version           *string         `json:"version"`
}

func badAccessRequest(w http.ResponseWriter, r *http.Request, code, detail string) {
	httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", detail, code, r.URL.Path)
}

// decodeExternalAccessRequest reads the one JSON object of a request, or
// answers it. The write rights of the assistant are refused in all of them: a
// caller must not take an ignored field for a granted right.
func decodeExternalAccessRequest(w http.ResponseWriter, r *http.Request) (req externalAccessRequest, ok bool) {
	body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	err := body.Decode(&req)
	if err == nil {
		if _, more := body.Token(); !errors.Is(more, io.EOF) {
			err = errors.New("data after the JSON object")
		}
	}
	if err != nil {
		badAccessRequest(w, r, "invalid_request", "invalid JSON body")
		return req, false
	}
	if req.WriteEnabled != nil || req.AllowedWriteTools != nil {
		badAccessRequest(w, r, "write_rights_unsupported", "an external access has write_scopes instead of single write tools")
		return req, false
	}
	return req, true
}

// externalAccessRights returns the checked name and read scopes of a request, or answers it.
func (h *Handler) externalAccessRights(w http.ResponseWriter, r *http.Request, req externalAccessRequest) (name string, scopes []agent.ReadScope, ok bool) {
	if req.Name != nil {
		name, ok = auth.NormalizeAPIKeyName(*req.Name)
	}
	if !ok {
		badAccessRequest(w, r, "invalid_name", "name must have 1 to 100 characters")
		return "", nil, false
	}
	if req.ReadScopes == nil {
		badAccessRequest(w, r, "invalid_read_scopes", "read_scopes is required")
		return "", nil, false
	}
	settings := agent.AccessSettings{ReadScopes: readScopesFrom(*req.ReadScopes)}
	if err := h.checkAccessNames(r.Context(), settings); err != nil {
		badAccessRequest(w, r, "invalid_read_scopes", publicerr.Text(err))
		return "", nil, false
	}
	return name, h.knownAccessSettings(r.Context(), settings).ReadScopes, true
}

// externalWriteScopes returns the checked areas a request lets the program
// change and the state of the access its user saw, or answers the request.
// Without the field both are nil, and the stored areas stay.
func (h *Handler) externalWriteScopes(w http.ResponseWriter, r *http.Request, req externalAccessRequest, readable []agent.ReadScope) (scopes []string, seen *time.Time, ok bool) {
	if req.WriteScopes == nil {
		return nil, nil, true
	}
	var names *[]string
	if json.Unmarshal(req.WriteScopes, &names) != nil || names == nil {
		badAccessRequest(w, r, "invalid_write_scopes", "write_scopes must be a list of areas")
		return nil, nil, false
	}
	areas := h.changeableAreas()
	scopes = []string{}
	for _, name := range *names {
		area := agent.ReadScope(name)
		switch {
		case !slices.Contains(areas, area):
			badAccessRequest(w, r, "invalid_write_scopes", fmt.Sprintf("nothing can be changed in this area: %q", name))
			return nil, nil, false
		case !slices.Contains(readable, area):
			badAccessRequest(w, r, "invalid_write_scopes", fmt.Sprintf("changing needs reading: %q", name))
			return nil, nil, false
		case !slices.Contains(scopes, name):
			scopes = append(scopes, name)
		}
	}
	if req.Version != nil {
		seen, ok = parseAccessVersion(*req.Version)
	}
	if !ok {
		badAccessRequest(w, r, "invalid_version", "write_scopes needs the version of the access it was decided on")
		return nil, nil, false
	}
	return scopes, seen, true
}

// The version of an access is its time of change in microseconds, the
// precision of the database. Callers only hand it back.
func accessVersion(at time.Time) string { return strconv.FormatInt(at.UnixMicro(), 10) }

func parseAccessVersion(version string) (*time.Time, bool) {
	micros, err := strconv.ParseInt(version, 10, 64)
	if err != nil {
		return nil, false
	}
	return new(time.UnixMicro(micros).UTC()), true
}

// newExternalAccessKey draws a key for the expiry of a request, or answers it.
func (h *Handler) newExternalAccessKey(w http.ResponseWriter, r *http.Request, userID string, expiresInDays json.RawMessage) (key database.NewAPIKey, text string, ok bool) {
	var days *int
	valid := expiresInDays != nil && json.Unmarshal(expiresInDays, &days) == nil
	if valid && days != nil {
		key.ExpiresAt, valid = auth.APIKeyExpiry(time.Now().UTC(), *days, auth.MaxAPIKeyExpiryDays)
	}
	if !valid {
		badAccessRequest(w, r, "invalid_expiry", "expires_in_days must be a number of days up to the limit, or null for a key without an end")
		return key, "", false
	}
	secret, err := auth.NewAPIKeySecret()
	if err != nil {
		slog.Error("draw key of external access failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create the key", r.URL.Path)
		return key, "", false
	}
	key.UserID, key.Prefix, key.Hash = userID, secret.Prefix, secret.Digest
	key.Session = middleware.GetSessionGeneration(r.Context())
	return key, secret.Text, true
}

// requireKeyIssuing admits a request that creates a key.
func (h *Handler) requireKeyIssuing(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return "", false
	}
	if !h.Settings.APIKeysEnabled() {
		httputil.WriteProblem(w, http.StatusForbidden, "Forbidden", "API keys are switched off in this installation", "api_keys_disabled", r.URL.Path)
		return "", false
	}
	return userID, h.enforceChatRateLimit(w, r, userID, "agent:access-key", 10)
}

// externalAccessID returns the ID of the path, or answers the request. What is
// no ID names no access.
func externalAccessID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeExternalAccessError(w, r, database.ErrAccessNotFound)
		return "", false
	}
	return id.String(), true
}

func writeExternalAccessError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, database.ErrAccessNotFound):
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "access not found", "access_not_found", r.URL.Path)
	case errors.Is(err, database.ErrAccessChanged):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", "the access was changed in the meantime", "access_changed", r.URL.Path)
	case errors.Is(err, database.ErrMaxAccessesReached):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", "the account has the highest number of external accesses", "max_accesses_reached", r.URL.Path)
	case errors.Is(err, database.ErrSessionsEnded), errors.Is(err, database.ErrAccountInactive):
		httputil.WriteProblem(w, http.StatusUnauthorized, "Unauthorized", "the session was ended", "session_expired", r.URL.Path)
	default:
		slog.Error("external access request failed", "method", r.Method, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to manage the external accesses", r.URL.Path)
	}
}

func (h *Handler) externalAccessResponse(ctx context.Context, access database.ExternalAccess) externalAccessResponse {
	return externalAccessResponse{
		ID: access.ID, Name: access.Name, Status: access.Status, KeyPrefix: access.KeyPrefix,
		ReadScopes:  h.knownAccessSettings(ctx, agent.AccessSettings{ReadScopes: readScopesFrom(access.ReadScopes)}).ReadScopes,
		WriteScopes: h.changeableScopes(access.WriteScopes), Version: accessVersion(access.UpdatedAt),
		CreatedAt: access.CreatedAt, KeyCreatedAt: access.KeyCreatedAt, ExpiresAt: access.ExpiresAt, LastUsedAt: access.LastUsedAt,
	}
}

// logAccessEvent notes a change of an external access in the sign-in log.
func (h *Handler) logAccessEvent(r *http.Request, userID, event, accessID, name string, more map[string]string) {
	details := map[string]string{"access_id": accessID, "name": name}
	maps.Copy(details, more)
	// The change is stored. A caller who leaves now must not hide it.
	h.DB.LogAuthEvent(context.WithoutCancel(r.Context()), userID, event, middleware.ClientIP(r), r.UserAgent(), details)
}

func keyEventDetails(access *database.ExternalAccess) map[string]string {
	expiresAt := ""
	if access.ExpiresAt != nil {
		expiresAt = access.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return map[string]string{"key_prefix": access.KeyPrefix, "expires_at": expiresAt}
}

// ListExternalAccesses handles GET /api/v1/agent/accesses.
func (h *Handler) ListExternalAccesses(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	accesses, err := h.DB.ExternalAccesses(r.Context(), userID)
	if err != nil {
		writeExternalAccessError(w, r, err)
		return
	}
	out := externalAccessListResponse{
		Accesses: []externalAccessResponse{}, MaxAccesses: database.MaxExternalAccesses, APIKeysEnabled: h.Settings.APIKeysEnabled(),
	}
	for _, access := range accesses {
		out.Accesses = append(out.Accesses, h.externalAccessResponse(r.Context(), access))
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, out)
}

// CreateExternalAccess handles POST /api/v1/agent/accesses.
func (h *Handler) CreateExternalAccess(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireKeyIssuing(w, r)
	if !ok {
		return
	}
	req, ok := decodeExternalAccessRequest(w, r)
	if !ok {
		return
	}
	if req.WriteScopes != nil {
		badAccessRequest(w, r, "invalid_write_scopes", "a new access can only read, change it to let it write")
		return
	}
	name, scopes, ok := h.externalAccessRights(w, r, req)
	if !ok || !h.admitReadScopes(w, r, scopes, nil) {
		return
	}
	key, text, ok := h.newExternalAccessKey(w, r, userID, req.ExpiresInDays)
	if !ok {
		return
	}
	access, err := h.DB.CreateExternalAccess(r.Context(), name, scopeNames(scopes), key)
	if err != nil {
		writeExternalAccessError(w, r, err)
		return
	}
	details := keyEventDetails(access)
	details["read_scopes"] = strings.Join(access.ReadScopes, ",")
	h.logAccessEvent(r, userID, "agent_access_created", access.ID, access.Name, details)
	httputil.WriteJSONNoCache(w, http.StatusCreated, externalAccessKeyResponse{Access: h.externalAccessResponse(r.Context(), *access), Key: text})
}

// PutExternalAccess handles PUT /api/v1/agent/accesses/{id}.
func (h *Handler) PutExternalAccess(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	id, ok := externalAccessID(w, r)
	if !ok {
		return
	}
	req, ok := decodeExternalAccessRequest(w, r)
	if !ok {
		return
	}
	name, scopes, ok := h.externalAccessRights(w, r, req)
	if !ok {
		return
	}
	writeScopes, seen, ok := h.externalWriteScopes(w, r, req, scopes)
	if !ok {
		return
	}
	current, err := h.DB.GetExternalAccess(r.Context(), userID, id)
	if err != nil {
		writeExternalAccessError(w, r, err)
		return
	}
	if !h.admitReadScopes(w, r, scopes, readScopesFrom(current.ReadScopes)) {
		return
	}
	access, err := h.DB.UpdateExternalAccess(r.Context(), userID, id, database.ExternalAccessChange{
		Name: name, ReadScopes: scopeNames(scopes), WriteScopes: writeScopes, Seen: seen,
	})
	if err != nil {
		writeExternalAccessError(w, r, err)
		return
	}
	h.logAccessEvent(r, userID, "agent_access_changed", access.ID, access.Name, map[string]string{
		"read_scopes": strings.Join(access.ReadScopes, ","), "write_scopes": strings.Join(access.WriteScopes, ","),
	})
	httputil.WriteJSONNoCache(w, http.StatusOK, h.externalAccessResponse(r.Context(), *access))
}

// ReplaceExternalAccessKey handles POST /api/v1/agent/accesses/{id}/key.
func (h *Handler) ReplaceExternalAccessKey(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireKeyIssuing(w, r)
	if !ok {
		return
	}
	id, ok := externalAccessID(w, r)
	if !ok {
		return
	}
	req, ok := decodeExternalAccessRequest(w, r)
	if !ok {
		return
	}
	if req.WriteScopes != nil {
		badAccessRequest(w, r, "invalid_write_scopes", "a new key changes no rights, change the access instead")
		return
	}
	key, text, ok := h.newExternalAccessKey(w, r, userID, req.ExpiresInDays)
	if !ok {
		return
	}
	access, err := h.DB.ReplaceExternalAccessKey(r.Context(), id, key)
	if err != nil {
		writeExternalAccessError(w, r, err)
		return
	}
	h.logAccessEvent(r, userID, "agent_access_key_replaced", access.ID, access.Name, keyEventDetails(access))
	httputil.WriteJSONNoCache(w, http.StatusCreated, externalAccessKeyResponse{Access: h.externalAccessResponse(r.Context(), *access), Key: text})
}

// EndExternalAccess handles DELETE /api/v1/agent/accesses/{id}.
func (h *Handler) EndExternalAccess(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAgentSettingsUser(w, r)
	if !ok {
		return
	}
	id, ok := externalAccessID(w, r)
	if !ok {
		return
	}
	name, err := h.DB.EndExternalAccess(r.Context(), userID, id)
	if err != nil {
		writeExternalAccessError(w, r, err)
		return
	}
	h.logAccessEvent(r, userID, "agent_access_ended", id, name, nil)
	w.WriteHeader(http.StatusNoContent)
}

func readScopesFrom(names []string) []agent.ReadScope {
	scopes := make([]agent.ReadScope, len(names))
	for i, name := range names {
		scopes[i] = agent.ReadScope(name)
	}
	return scopes
}

func scopeNames(scopes []agent.ReadScope) []string {
	names := make([]string, len(scopes))
	for i, scope := range scopes {
		names[i] = string(scope)
	}
	return names
}
