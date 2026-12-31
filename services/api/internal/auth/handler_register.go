package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// isBootstrapMode reports whether the installation has zero users (henne-ei
// case). Used by the Register handler to allow the first admin to register
// regardless of REGISTRATION_MODE, and by AuthConfig to signal the frontend
// to show a dedicated "create first admin" setup UI.
//
// Semantics:
//   - (false, nil) — no DB wired. Expected in unit tests with the stub Handler
//     (see testHandler in handler_test.go). Returning false means "treat as
//     normal install" which is the correct default for tests that exercise
//     non-bootstrap code paths.
//   - (true, nil) — DB reports zero non-deleted users. First admin flow.
//   - (false, err) — DB query failed. Callers decide the policy: Register
//     treats it as fatal (returns 500) because proceeding with the wrong
//     registration mode would be unsafe; AuthConfig logs and falls back to
//     false because the public config endpoint must stay responsive and
//     exposing the bootstrap UI on a transient DB outage would be a worse UX
//     than a login form that can't temporarily authenticate.
func (h *Handler) isBootstrapMode(ctx context.Context) (bool, error) {
	if h.DB == nil || h.DB.Pool == nil {
		return false, nil
	}
	hasUsers, err := h.DB.HasActiveUsers(ctx)
	if err != nil {
		return false, err
	}
	return !hasUsers, nil
}

// Register handles POST /auth/register.
func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Email    string `json:"email"`
		Username string `json:"username"`
		Password string `json:"password"`
		Locale   string `json:"locale"` // optional interface language of the new account
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	// Bootstrap: If no users exist, allow registration regardless of mode.
	isBootstrap, bsErr := h.isBootstrapMode(r.Context())
	if bsErr != nil {
		slog.Error("bootstrap check failed", "error", bsErr)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Capture one trusted policy before validation or any external work.
	mode, isActive, policyErr := passwordRegistrationPolicy(h.Settings.Get("registration.mode"), isBootstrap)
	if policyErr != nil {
		w.Header().Set("Retry-After", "5")
		httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
		return
	}
	if mode == "invite" {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "registration_disabled"})
		return
	}

	// Normalize email (I3).
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.Username = strings.TrimSpace(req.Username)

	// Validate inputs.
	if req.Email == "" || req.Username == "" || req.Password == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "email, username, and password required"})
		return
	}

	// Email format validation (I4).
	if _, err := mail.ParseAddress(req.Email); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_email"})
		return
	}

	// Username validation (M10) — shared rules with settings.go.
	if errKey := ValidateUsername(req.Username); errKey != "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": errKey})
		return
	}

	if req.Locale != "" && !model.IsSupportedUserLocale(req.Locale) {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_locale"})
		return
	}

	if len(req.Password) < 10 {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_too_short"})
		return
	}
	if len(req.Password) > 1000 {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_too_long"})
		return
	}

	// Keep admission and mail preflight tied to one SMTP observation.
	smtpConfigured := h.Mailer.IsConfigured()
	if mode == "open" && !smtpConfigured {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "smtp_not_configured"})
		return
	}

	var linkMail *linkMailer
	if !isBootstrap && smtpConfigured {
		var err error
		linkMail, err = h.Mailer.prepareLinkEmail()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
			return
		}
	}

	// HIBP check — always, not just open mode (M12).
	compromised, err := CheckHIBP(req.Password)
	if err != nil {
		slog.Warn("HIBP check failed", "error", err)
		// Don't block registration on HIBP failure.
	} else if compromised {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_compromised"})
		return
	}

	// Check email collision — return 201 regardless to prevent enumeration (M7).
	exists, err := h.DB.CheckEmailCollision(r.Context(), req.Email)
	if err != nil {
		slog.Error("check email collision failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if exists {
		// Silent — don't reveal email existence (M7).
		httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]string{"status": "verification_email_sent"})
		return
	}

	// Hash password with argon2id.
	hash, err := argon2id.CreateHash(req.Password, GetArgon2Params())
	if err != nil {
		slog.Error("hash password failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	var verificationToken string
	var verificationTokenHash string
	if !isBootstrap {
		verificationToken, err = GenerateToken()
		if err != nil {
			slog.Error("generate verification token failed", "error", err)
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return
		}
		verificationTokenHash = HashToken(verificationToken)
	}

	// Create user.
	ip := net.ParseIP(middleware.ClientIP(r))
	var user *model.User
	if isBootstrap {
		user, err = h.DB.CreateBootstrapAdminSeeded(r.Context(), req.Email, req.Username, hash, ip, h.seedSystemArtifactsTx,
			database.WithInitialLocale(req.Locale))
		if err == nil && user == nil {
			// Race: someone else just created the first user.
			httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "admin_already_created"})
			return
		}
	} else {
		user, err = h.DB.CreateUserWithPasswordAndEmailTokenSeeded(r.Context(), req.Email, req.Username, hash, "email", ip, isActive, !isActive,
			verificationTokenHash, "verification", time.Now().Add(24*time.Hour), h.seedSystemArtifactsTx,
			database.WithInitialLocale(req.Locale))
	}
	if err != nil {
		slog.Error("create user failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	slog.Info("auth.register", "user_id", user.ID, "mode", mode)
	h.logEvent(user.ID, "register", middleware.ClientIP(r), r.UserAgent(), map[string]string{"mode": mode})

	if !isBootstrap {
		// In approval mode, notify admins about the pending registration.
		if mode == "approval" {
			if smtpConfigured {
				h.later(func() { h.notifyAdminsNewRegistration(user) })
			}
		}

		// Send verification email (async) — send the RAW token, not the hash.
		if linkMail != nil {
			linkMail.SendVerificationEmail(user.ID, req.Email, ResolveEmailLocale(user.Locale), req.Username, verificationToken)
			httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]string{"status": "verification_email_sent"})
		} else {
			httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]string{"status": "created"})
		}
	} else {
		// Bootstrap admin: email is pre-verified, no verification mail needed.
		httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]string{"status": "admin_created"})
	}
}

// ResendVerification handles POST /auth/resend-verification.
// Requires authentication (user must already be logged in).
func (h *Handler) ResendVerification(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	user, err := h.DB.GetUserByID(r.Context(), userID)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if user.EmailVerified {
		httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "already_verified"})
		return
	}
	if !h.Mailer.IsConfigured() {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "smtp_not_configured"})
		return
	}
	if user.Email == nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "no_email_configured"})
		return
	}
	linkMail, err := h.Mailer.prepareLinkEmail()
	if err != nil {
		w.Header().Set("Retry-After", "5")
		httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
		return
	}

	token, err := GenerateToken()
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if err := h.DB.CreateEmailToken(r.Context(), uuid.MustParse(userID), HashToken(token), "verification",
		time.Now().Add(24*time.Hour)); err != nil {
		slog.Error("create email token failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	h.later(func() {
		linkMail.SendVerificationEmail(userID, *user.Email, ResolveEmailLocale(user.Locale), user.Username, token)
	})
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "verification_email_sent"})
}

// ResendVerificationByEmail handles POST /auth/resend-verification-email.
// It is intentionally unauthenticated because unverified email-registration
// users cannot receive a normal session token. The response is always generic
// for syntactically valid email addresses to avoid account enumeration.
func (h *Handler) ResendVerificationByEmail(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Email) == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "email_required"})
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_email"})
		return
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "ok"})
	if !h.RL.Allow("resend-email:"+email, 3.0/3600, 3) {
		return
	}

	h.later(func() {
		ctx, cancel := context.WithTimeout(h.shutdownCtx, 30*time.Second)
		defer cancel()

		user, err := h.DB.GetSignInUserByEmail(ctx, email)
		if err != nil || user.Email == nil || user.EmailVerified {
			return
		}
		if user.RegistrationSrc == nil || *user.RegistrationSrc != "email" {
			return
		}
		if !h.Mailer.IsConfigured() {
			slog.Warn("resend-verification-email: SMTP not configured")
			return
		}
		linkMail, err := h.Mailer.prepareLinkEmail()
		if err != nil {
			slog.Warn("email not queued: application URL unavailable")
			return
		}
		token, err := GenerateToken()
		if err != nil {
			slog.Error("resend-verification-email: generate token failed", "error", err)
			return
		}
		if err := h.DB.CreateEmailToken(dbaccount.As(ctx, user.ID), uuid.MustParse(user.ID), HashToken(token), "verification",
			time.Now().Add(24*time.Hour)); err != nil {
			slog.Error("resend-verification-email: create email token failed", "error", err)
			return
		}
		linkMail.SendVerificationEmail(user.ID, *user.Email, ResolveEmailLocale(user.Locale), user.Username, token)
	})
}

// VerifyEmail handles POST /auth/verify-email.
func (h *Handler) VerifyEmail(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "token required"})
		return
	}

	tokenHash := HashToken(req.Token)
	userID, err := h.DB.ConsumeEmailToken(r.Context(), tokenHash, "verification")
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid or expired token"})
		return
	}

	r = r.WithContext(dbaccount.As(r.Context(), userID.String()))

	if err := h.DB.SetEmailVerified(r.Context(), userID.String()); err != nil {
		slog.Error("set email verified failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "verified"})
}
