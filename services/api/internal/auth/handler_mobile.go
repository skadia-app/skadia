package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/mail"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// MobileLogin handles POST /auth/mobile/login.
// Same validation, timing equalization and progressive delays as Login,
// but returns tokens in the response body (no cookie).
func (h *Handler) MobileLogin(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	if req.Email == "" || req.Password == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "email_and_password_required"})
		return
	}
	if _, err := mail.ParseAddress(req.Email); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_email"})
		return
	}

	user := h.authenticateUser(w, r, req.Email, req.Password)
	if user == nil {
		return
	}

	h.issueMobileTokens(w, r, user)
}

// issueMobileTokens generates JWT + refresh token and writes both in the response body.
// Used by mobile login and PKCE exchange handlers.
func (h *Handler) issueMobileTokens(w http.ResponseWriter, r *http.Request, user *model.User) {
	access, refresh, err := h.newSession(r, user, "")
	if err != nil {
		writeSessionError(w, err)
		return
	}

	resp := map[string]any{
		"token":             access,
		refreshTokenBodyKey: refresh,
	}
	if user.MustChangePassword {
		resp["must_change_password"] = true
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

// MobileRefresh handles POST /auth/mobile/refresh — atomic token rotation with body-based tokens.
func (h *Handler) MobileRefresh(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.RefreshToken == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "refresh_token_required"})
		return
	}

	tokenHash := HashToken(req.RefreshToken)

	userID, familyID, generation, err := h.DB.RotateRefreshToken(r.Context(), tokenHash)
	if err != nil {
		h.handleRefreshReuse(r.Context(), tokenHash)
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "session_expired"})
		return
	}

	r, user, reason := h.sessionUser(r, userID.String(), generation)
	if reason != "" {
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": reason})
		return
	}

	access, refresh, err := h.newSession(r, user, familyID)
	if err != nil {
		writeSessionError(w, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"token":             access,
		refreshTokenBodyKey: refresh,
	})
}

// MobileExchange handles POST /auth/mobile/exchange (PKCE).
//
// NOTE: Mobile social login is not yet fully implemented. The web social callback
// (SocialCallback) always creates auth codes WITHOUT a code_challenge, so only
// web ExchangeCode can consume them. To enable mobile social login, the social
// flow needs to accept a code_challenge parameter from the mobile app and store
// it with the auth code. See spec Section 3.5.
//
// Consumes a short-lived auth code with S256 code_verifier validation
// and returns tokens in the body.
func (h *Handler) MobileExchange(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Code         string `json:"code"`
		CodeVerifier string `json:"code_verifier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Code == "" || req.CodeVerifier == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "code and code_verifier required"})
		return
	}

	codeHash := HashToken(req.Code)
	_, codeChallenge, _, err := h.DB.GetAuthCode(r.Context(), codeHash)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid or expired code"})
		return
	}

	// Verify PKCE: S256(code_verifier) must match stored code_challenge.
	if codeChallenge == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "code not issued for PKCE"})
		return
	}
	computedChallenge := computeS256Challenge(req.CodeVerifier)
	if computedChallenge != codeChallenge {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid code_verifier"})
		return
	}

	h.finishCodeExchange(w, r, codeHash, h.issueMobileTokens)
}

// computeS256Challenge computes the S256 PKCE code challenge.
// S256: BASE64URL(SHA256(code_verifier))
func computeS256Challenge(verifier string) string {
	hash := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}

// MobileLogout handles POST /auth/mobile/logout — revoke entire token family.
func (h *Handler) MobileLogout(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.RefreshToken == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "refresh_token_required"})
		return
	}

	tokenHash := HashToken(req.RefreshToken)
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

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "logged_out"})
}
