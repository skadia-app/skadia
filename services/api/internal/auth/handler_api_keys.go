package auth

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const (
	maxActiveAPIKeysPerUser = 25
	minAPIKeyExpiry         = 1 * time.Hour
	maxAPIKeyExpiryDays     = 3650
	maxAdminFullExpiryDays  = 90
)

func (h *Handler) apiKeysEnabled() bool {
	if h.Settings == nil {
		return true
	}
	return h.Settings.Get("auth.api_keys_enabled").Value != "false"
}

// ListMyAPIKeys handles GET /api/v1/auth/api-keys (JWT-only).
func (h *Handler) ListMyAPIKeys(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	isAdmin := middleware.GetIsAdmin(r.Context())

	keys, activeCount, err := h.DB.ListUserAPIKeys(r.Context(), userID)
	if err != nil {
		slog.Error("list my api keys failed", "error", err, "user_id", userID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	availableScopes := make([]string, 0, len(middleware.AllAPIKeyScopes))
	availableScopes = append(availableScopes, middleware.AllUserScopes...)
	if isAdmin {
		availableScopes = append(availableScopes, middleware.AllAdminScopes...)
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"api_keys_enabled": h.apiKeysEnabled(),
		"api_keys":         keys,
		"max_active_keys":  maxActiveAPIKeysPerUser,
		"active_count":     activeCount,
		"available_scopes": availableScopes,
	})
}

// CreateMyAPIKey handles POST /api/v1/auth/api-keys (JWT-only).
func (h *Handler) CreateMyAPIKey(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	if !h.apiKeysEnabled() {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "api_keys_disabled"})
		return
	}

	userID := middleware.GetUserID(r.Context())
	isAdmin := middleware.GetIsAdmin(r.Context())

	var req struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays *int     `json:"expires_in_days"`
		ExpiresAt     *string  `json:"expires_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	name := strings.TrimSpace(req.Name)
	nameLen := utf8.RuneCountInString(name)
	if nameLen < 1 || nameLen > 100 {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_name"})
		return
	}

	scopes, ok := middleware.NormalizeAPIKeyScopes(req.Scopes)
	if !ok {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_scopes"})
		return
	}

	hasAdminScope := false
	hasAdminFull := false
	for _, s := range scopes {
		if middleware.IsAdminAPIKeyScope(s) {
			hasAdminScope = true
		}
		if s == middleware.ScopeAdminFull {
			hasAdminFull = true
		}
	}
	if hasAdminScope && !isAdmin {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "admin_scope_forbidden"})
		return
	}

	hasDays := req.ExpiresInDays != nil
	hasTimestamp := req.ExpiresAt != nil
	if hasDays && hasTimestamp {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_expiry"})
		return
	}

	now := time.Now().UTC()
	maxDays := maxAPIKeyExpiryDays
	if hasAdminFull {
		maxDays = maxAdminFullExpiryDays
	}
	maxExpiresAt := now.Add(time.Duration(maxDays) * 24 * time.Hour)

	var expiresAt *time.Time
	switch {
	case hasDays:
		days := *req.ExpiresInDays
		if days < 1 || days > maxDays {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_expiry"})
			return
		}
		t := now.Add(time.Duration(days) * 24 * time.Hour)
		expiresAt = &t
	case hasTimestamp:
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.ExpiresAt))
		if err != nil {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_expiry"})
			return
		}
		t := parsed.UTC()
		if t.Before(now.Add(minAPIKeyExpiry)) || t.After(maxExpiresAt) {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_expiry"})
			return
		}
		expiresAt = &t
	default:
		if hasAdminFull {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "admin_full_requires_expiry"})
			return
		}
	}

	// High-entropy 256-bit CSPRNG bearer token (not a low-entropy password).
	rawToken, err := GenerateToken()
	if err != nil {
		slog.Error("create api key: generate token failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	issuedToken := middleware.APITokenPrefix + rawToken
	keyPrefix := issuedToken[:12]
	tokenDigest := HashToken(issuedToken)

	entry, err := h.DB.CreateAPIKey(r.Context(), database.NewAPIKey{
		UserID: userID, Name: name, Prefix: keyPrefix, Hash: tokenDigest, Scopes: scopes, ExpiresAt: expiresAt,
		Session: middleware.GetSessionGeneration(r.Context()), MaxActive: maxActiveAPIKeysPerUser,
	})
	if err != nil {
		if credentialRefused(err) {
			httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "session_expired"})
			return
		}
		if errors.Is(err, database.ErrMaxAPIKeysReached) {
			httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "max_api_keys_reached"})
			return
		}
		slog.Error("create api key failed", "error", err, "user_id", userID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	expiresAtStr := ""
	if entry.ExpiresAt != nil {
		expiresAtStr = entry.ExpiresAt.UTC().Format(time.RFC3339)
	}
	h.logEvent(userID, "api_key_created", middleware.ClientIP(r), r.UserAgent(), map[string]string{
		"key_id":     entry.ID,
		"key_prefix": entry.KeyPrefix,
		"name":       entry.Name,
		"scopes":     strings.Join(entry.Scopes, ","),
		"expires_at": expiresAtStr,
	})
	slog.Info("api key created", "user_id", userID, "key_id", entry.ID, "key_prefix", entry.KeyPrefix, "has_admin", slices.Contains(entry.Scopes, middleware.ScopeAdminFull) || slices.Contains(entry.Scopes, middleware.ScopeAdminOps))

	httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]any{
		"api_key": entry,
		"key":     issuedToken,
	})
}

// RevokeMyAPIKey handles DELETE /api/v1/auth/api-keys/{id} (JWT-only).
func (h *Handler) RevokeMyAPIKey(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	keyID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(keyID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_api_key_id"})
		return
	}

	prefix, name, alreadyRevoked, found, err := h.DB.RevokeUserAPIKey(r.Context(), userID, keyID, userID)
	if err != nil {
		slog.Error("revoke my api key failed", "error", err, "user_id", userID, "key_id", keyID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !found {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "api_key_not_found"})
		return
	}

	if !alreadyRevoked {
		h.logEvent(userID, "api_key_revoked", middleware.ClientIP(r), r.UserAgent(), map[string]string{
			"key_id":     keyID,
			"key_prefix": prefix,
			"name":       name,
		})
		slog.Info("api key revoked", "user_id", userID, "key_id", keyID, "key_prefix", prefix)
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "api_key_revoked"})
}

// AdminListUserAPIKeys handles GET /api/v1/admin/users/{id}/api-keys.
func (h *Handler) AdminListUserAPIKeys(w http.ResponseWriter, r *http.Request) {
	targetID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(targetID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_user_id"})
		return
	}

	exists, err := h.DB.UserExists(r.Context(), targetID)
	if err != nil {
		slog.Error("admin list user api keys: user check failed", "error", err, "target_user_id", targetID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !exists {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "user_not_found"})
		return
	}

	limit, offset := httputil.ParsePagination(r, 50, 200)
	keys, total, activeCount, err := h.DB.ListUserAPIKeysPaginated(r.Context(), targetID, limit, offset)
	if err != nil {
		slog.Error("admin list user api keys failed", "error", err, "target_user_id", targetID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"api_keys":     keys,
		"total":        total,
		"active_count": activeCount,
		"limit":        limit,
		"offset":       offset,
	})
}

// AdminRevokeUserAPIKey handles DELETE /api/v1/admin/users/{id}/api-keys/{keyId}.
func (h *Handler) AdminRevokeUserAPIKey(w http.ResponseWriter, r *http.Request) {
	targetID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(targetID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_user_id"})
		return
	}
	keyID := chi.URLParam(r, "keyId")
	if _, err := uuid.Parse(keyID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_api_key_id"})
		return
	}

	exists, err := h.DB.UserExists(r.Context(), targetID)
	if err != nil {
		slog.Error("admin revoke user api key: user check failed", "error", err, "target_user_id", targetID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !exists {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "user_not_found"})
		return
	}

	adminID := middleware.GetUserID(r.Context())
	prefix, _, alreadyRevoked, found, err := h.DB.RevokeUserAPIKey(r.Context(), targetID, keyID, adminID)
	if err != nil {
		slog.Error("admin revoke user api key failed", "error", err, "target_user_id", targetID, "key_id", keyID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !found {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "api_key_not_found"})
		return
	}

	if !alreadyRevoked {
		h.logEvent(adminID, "admin_revoke_api_key", middleware.ClientIP(r), r.UserAgent(), map[string]string{
			"target_user_id": targetID,
			"key_id":         keyID,
			"key_prefix":     prefix,
		})
		slog.Info("admin revoked user api key", "admin_id", adminID, "target_user_id", targetID, "key_id", keyID)
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "api_key_revoked"})
}

// AdminRevokeAllUserAPIKeys handles POST /api/v1/admin/users/{id}/revoke-api-keys.
func (h *Handler) AdminRevokeAllUserAPIKeys(w http.ResponseWriter, r *http.Request) {
	targetID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(targetID); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_user_id"})
		return
	}

	exists, err := h.DB.UserExists(r.Context(), targetID)
	if err != nil {
		slog.Error("admin revoke all user api keys: user check failed", "error", err, "target_user_id", targetID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if !exists {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "user_not_found"})
		return
	}

	adminID := middleware.GetUserID(r.Context())
	count, err := h.DB.RevokeAllUserAPIKeys(r.Context(), targetID, adminID)
	if err != nil {
		slog.Error("admin revoke all user api keys failed", "error", err, "target_user_id", targetID)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	h.logEvent(adminID, "admin_revoke_all_api_keys", middleware.ClientIP(r), r.UserAgent(), map[string]string{
		"target_user_id": targetID,
		"revoked_count":  strconv.FormatInt(count, 10),
	})
	slog.Info("admin revoked all user api keys", "admin_id", adminID, "target_user_id", targetID, "revoked_count", count)

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"status":        "api_keys_revoked",
		"revoked_count": count,
	})
}
