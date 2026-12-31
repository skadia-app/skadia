package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const maxAuthBodySize = 4096 // 4 KB auth payload limit

// limitBody restricts the request body to maxAuthBodySize.
func limitBody(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodySize)
}

// Handler handles all auth-related HTTP requests.
type Handler struct {
	DB             *database.DB
	Config         *config.Config
	Settings       *settings.SettingsStore
	Mailer         *Mailer
	RL             *middleware.RateLimiter // for per-email rate limiting (body-parsed)
	WatcherManager *shadowfs.WatcherManager
	ShadowFS       shadowfs.ShadowFS   // unified storage (nil = legacy ShadowFS only)
	ArtifactStore  gdprartifacts.Store // GDPR short-lived export/import artifacts
	// MapLayerProxyTarget decides which servers imported map layers may use, see dataimport.Engine.
	MapLayerProxyTarget model.ProxyTargetCheck
	secret              []byte          // decoded JWT secret
	shutdownCtx         context.Context // server lifecycle context for background goroutines
}

// NewHandler creates an auth handler. shutdownCtx should be the server's
// lifecycle context so background goroutines (e.g. ForgotPassword email)
// are cancelled on graceful shutdown.
func NewHandler(db *database.DB, cfg *config.Config, st *settings.SettingsStore, mailer *Mailer, rl *middleware.RateLimiter, shutdownCtx context.Context) *Handler {
	return &Handler{
		DB:          db,
		Config:      cfg,
		Settings:    st,
		Mailer:      mailer,
		RL:          rl,
		secret:      cfg.JWTSecretBytes,
		shutdownCtx: shutdownCtx,
	}
}

// later runs work of a request after its response. The work ends with the
// server and names the rights it needs itself.
func (h *Handler) later(run func()) {
	dbaccount.Go(h.shutdownCtx, func(context.Context) { run() })
}

// logEvent records an audit event without delaying the response.
func (h *Handler) logEvent(userID, eventType, ip, userAgent string, details map[string]string) {
	h.later(func() { h.DB.LogAuthEvent(h.shutdownCtx, userID, eventType, ip, userAgent, details) })
}

// Login handles POST /auth/login.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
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

	h.issueTokensAndRespond(w, r, user)
}

// authenticateUser validates email/password credentials with timing equalization.
// Every early-return path calls argon2id.ComparePasswordAndHash(dummy) to ensure
// constant response time regardless of which guard triggered (user-not-found,
// inactive, delayed, no-password). This prevents user enumeration via timing.
// Returns the authenticated user or writes an error response and returns nil.
func (h *Handler) authenticateUser(w http.ResponseWriter, r *http.Request, email, password string) *model.User {
	// Normalize email.
	email = strings.ToLower(strings.TrimSpace(email))

	// Password max length guard (prevent argon2id DoS).
	if len(password) > 1000 {
		_, _ = argon2id.ComparePasswordAndHash(password[:100], GetDummyHash())
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
		return nil
	}

	// 1. Per-email rate limit (5/15min).
	if !h.RL.Allow("login-email:"+email, 5.0/900, 5) {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "too_many_requests"})
		return nil
	}

	// 2. Lookup user.
	user, err := h.DB.GetSignInUserByEmail(r.Context(), email)
	if err != nil {
		// User not found — timing equalization.
		_, _ = argon2id.ComparePasswordAndHash(password, GetDummyHash())
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
		return nil
	}

	r = r.WithContext(dbaccount.As(r.Context(), user.ID))

	// 3. Check is_active BEFORE password verify (I21 fix — no info leak with timing equalization).
	if !user.IsActive {
		if user.PendingApproval && user.PasswordHash != nil {
			// Pending-approval: verify real password before revealing pending state.
			// Only users who prove they own the account learn it is awaiting approval.
			match, err := argon2id.ComparePasswordAndHash(password, *user.PasswordHash)
			if err != nil || !match {
				_ = h.DB.UpdateLoginFailure(r.Context(), user.ID)
				httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
				return nil
			}
			httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "account_pending_approval"})
		} else {
			_, _ = argon2id.ComparePasswordAndHash(password, GetDummyHash())
			httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
		}
		return nil
	}

	// 4. Progressive delay check.
	if user.LoginDelayUntil != nil && time.Now().Before(*user.LoginDelayUntil) {
		_, _ = argon2id.ComparePasswordAndHash(password, GetDummyHash())
		retryAfter := int(time.Until(*user.LoginDelayUntil).Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "account_delayed"})
		return nil
	}

	// 5. No password set (OAuth-only user).
	if user.PasswordHash == nil {
		_, _ = argon2id.ComparePasswordAndHash(password, GetDummyHash())
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
		return nil
	}

	// 6. Verify password.
	match, err := argon2id.ComparePasswordAndHash(password, *user.PasswordHash)
	if err != nil || !match {
		_ = h.DB.UpdateLoginFailure(r.Context(), user.ID)
		h.logEvent(user.ID, "login_failure", middleware.ClientIP(r), r.UserAgent(), nil)
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
		return nil
	}

	// 7. Email self-registrations must verify the address before receiving tokens.
	if user.RegistrationSrc != nil && *user.RegistrationSrc == "email" && !user.EmailVerified {
		slog.Info("auth.login_email_unverified", "user_id", user.ID)
		if err := h.DB.LogAuthEventStrict(r.Context(), user.ID, "login_email_unverified", middleware.ClientIP(r), r.UserAgent(), map[string]string{"method": "email"}); err != nil {
			slog.Error("log unverified email login failed", "user_id", user.ID, "error", err)
		}
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "email_not_verified"})
		return nil
	}

	// 8. Success — clear delays.
	if err := h.DB.UpdateLoginSuccess(r.Context(), user.ID); err != nil {
		slog.Error("update login success failed", "error", err)
	}

	slog.Info("auth.login_success", "user_id", user.ID, "method", "email")
	h.logEvent(user.ID, "login_success", middleware.ClientIP(r), r.UserAgent(), map[string]string{"method": "email"})

	return user
}

// sessionUser checks the account after a code exchange or refresh. Keep
// subsequent database work on the account selected by the consumed credential.
func (h *Handler) sessionUser(r *http.Request, userID string) (*http.Request, *model.User, string) {
	r = r.WithContext(dbaccount.As(r.Context(), userID))
	user, err := h.DB.GetUserByID(r.Context(), userID)
	if err != nil {
		return r, nil, "account_inactive"
	}
	if user.IsActive {
		return r, user, ""
	}
	if user.PendingApproval {
		return r, nil, "account_pending_approval"
	}
	return r, nil, "account_inactive"
}

// issueTokensAndRespond generates JWT + refresh token and writes the response.
// Shared by login, social callback, and token exchange handlers.
func (h *Handler) issueTokensAndRespond(w http.ResponseWriter, r *http.Request, user *model.User) {
	r = r.WithContext(dbaccount.As(r.Context(), user.ID))
	// Issue JWT.
	jwtToken, err := IssueJWT(user.ID, user.IsAdmin, user.EmailVerified, user.MustChangePassword, h.secret)
	if err != nil {
		slog.Error("issue JWT failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Generate refresh token.
	token, err := GenerateToken()
	if err != nil {
		slog.Error("generate refresh token failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	tokenHash := HashToken(token)
	familyID, err := GenerateFamily()
	if err != nil {
		slog.Error("generate family ID failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	ip := net.ParseIP(middleware.ClientIP(r))

	if err := h.DB.CreateRefreshToken(r.Context(), user.ID, familyID, tokenHash,
		r.UserAgent(), ip, time.Now().Add(RefreshTokenExpiry)); err != nil {
		slog.Error("create refresh token failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Set refresh token as HttpOnly cookie.
	h.setAppURLCookie(w, refreshCookie(token))

	resp := map[string]any{"token": jwtToken}
	if user.MustChangePassword {
		resp["must_change_password"] = true
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}
