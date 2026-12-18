package auth

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Refresh handles POST /auth/refresh (web, cookie-based).
//
// Concurrent refresh behavior: If two tabs refresh simultaneously, the first
// succeeds and the second triggers reuse detection, revoking the entire family.
// This is the correct security behavior — it prevents stolen-token replay.
// The web client shares concurrent requests and serializes rotation across tabs.
func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(RefreshCookieName)
	if err != nil || cookie.Value == "" {
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "session_expired"})
		return
	}

	tokenHash := HashToken(cookie.Value)

	// Limit the stable family, not the rotating cookie. A 429 must leave the
	// current token usable so the browser can retry after the bucket refills.
	if h.RL != nil {
		family, err := h.DB.ActiveRefreshFamily(r.Context(), tokenHash)
		if err != nil {
			slog.Error("check refresh session failed", "error", err)
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return
		}
		if family != "" && !h.RL.Allow("refresh-family:"+family, 1, 60) {
			w.Header().Set("Retry-After", "1")
			httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "too_many_requests"})
			return
		}
	}

	// Atomic rotation: UPDATE ... SET revoked = true WHERE ... AND NOT revoked RETURNING ...
	userID, familyID, _, err := h.DB.RotateRefreshToken(r.Context(), tokenHash)
	if err != nil {
		h.handleRefreshReuse(r.Context(), tokenHash)
		// Fall B + C: same response (no info leak).
		h.clearRefreshCookie(w)
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "session_expired"})
		return
	}

	// Ensure user is still active (deactivated users must not keep refreshing).
	user, err := h.DB.GetUserByID(r.Context(), userID.String())
	if err != nil {
		h.clearRefreshCookie(w)
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "account_inactive"})
		return
	}
	if !user.IsActive {
		h.clearRefreshCookie(w)
		errCode := "account_inactive"
		if user.PendingApproval {
			errCode = "account_pending_approval"
		}
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": errCode})
		return
	}

	// Fall A: Token was valid, now revoked. Issue new token in same family.
	newToken, err := GenerateToken()
	if err != nil {
		slog.Error("generate refresh token failed", "error", err)
		h.clearRefreshCookie(w)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	newHash := HashToken(newToken)
	ip := net.ParseIP(middleware.ClientIP(r))

	if err := h.DB.CreateRefreshToken(r.Context(), userID.String(), familyID, newHash,
		r.UserAgent(), ip, time.Now().Add(RefreshTokenExpiry)); err != nil {
		slog.Error("create new refresh token failed", "error", err)
		h.clearRefreshCookie(w)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Issue new JWT.
	jwt, err := IssueJWT(user.ID, user.IsAdmin, user.EmailVerified, user.MustChangePassword, h.secret)
	if err != nil {
		slog.Error("issue JWT on refresh failed", "error", err)
		h.clearRefreshCookie(w)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Set new refresh cookie.
	h.setAppURLCookie(w, refreshCookie(newToken))

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"token": jwt})
}

// Logout handles POST /auth/logout — revoke entire token family + clear cookie.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(RefreshCookieName)
	if err == nil && cookie.Value != "" {
		tokenHash := HashToken(cookie.Value)
		// Revoke the token AND its entire family.
		_, familyID, _, rotateErr := h.DB.RotateRefreshToken(r.Context(), tokenHash)
		if rotateErr == nil && familyID != "" {
			_ = h.DB.RevokeTokenFamily(r.Context(), familyID)
		} else {
			// Fallback: if token was already revoked, still try to revoke its family.
			if fallbackFamily, fbErr := h.DB.GetTokenFamily(r.Context(), tokenHash); fbErr == nil && fallbackFamily != "" {
				_ = h.DB.RevokeTokenFamily(r.Context(), fallbackFamily)
			}
		}
	}
	h.clearRefreshCookie(w)
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

// handleRefreshReuse checks if a failed rotation was a reuse attempt and revokes the family.
func (h *Handler) handleRefreshReuse(ctx context.Context, tokenHash string) {
	familyID, err := h.DB.GetTokenFamily(ctx, tokenHash)
	if err != nil {
		return // token not found at all — not reuse
	}
	// Token exists but was already revoked → reuse detected.
	slog.Warn("refresh token reuse detected", "token_hash_prefix", tokenHash[:min(8, len(tokenHash))])
	_ = h.DB.RevokeTokenFamily(ctx, familyID)
}

// clearRefreshCookie sends a Set-Cookie that deletes the refresh cookie.
func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	h.setAppURLCookie(w, refreshCookie("").cleared())
}

// refreshCookie describes the refresh-token cookie. It is set through
// setAppURLCookie, so Secure follows the effective app.url setting.
func refreshCookie(token string) authCookie {
	return authCookie{
		name:     RefreshCookieName,
		value:    token,
		path:     "/api/v1/auth",
		sameSite: http.SameSiteStrictMode,
		maxAge:   RefreshCookieMaxAge,
	}
}
