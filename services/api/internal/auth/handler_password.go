package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// ForgotPassword handles POST /auth/forgot-password.
// Responds immediately (200) — background goroutine handles user lookup + email.
// This prevents timing-based user enumeration.
func (h *Handler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "email_required"})
		return
	}

	// Normalize email (I3).
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	// Email format validation (I4).
	if _, err := mail.ParseAddress(req.Email); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_email"})
		return
	}

	// Per-email rate limit: 3 requests per hour (I7).
	// Always return 200 to prevent enumeration.
	if !h.RL.Allow("forgot-email:"+req.Email, 3.0/3600, 3) {
		httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}

	// Respond immediately — no timing leak.
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "ok"})

	// Background: lookup user, generate token, send email.
	go func() {
		// Derive from shutdownCtx (not request context) because the HTTP response
		// has already been sent. The 30s timeout limits goroutine lifetime, and
		// shutdownCtx ensures cancellation on server shutdown.
		ctx, cancel := context.WithTimeout(h.shutdownCtx, 30*time.Second)
		defer cancel()

		user, err := h.DB.GetSignInUserByEmail(ctx, req.Email)
		if err != nil {
			return // user not found — silently ignore
		}

		if !h.Mailer.IsConfigured() {
			slog.Warn("forgot-password: SMTP not configured, cannot send reset email")
			return
		}

		linkMail, err := h.Mailer.prepareLinkEmail()
		if err != nil {
			slog.Warn("email not queued: application URL unavailable")
			return
		}
		token, err := GenerateToken()
		if err != nil {
			slog.Error("forgot-password: generate token failed", "error", err)
			return
		}

		tokenHash := HashToken(token)
		if err := h.DB.CreateEmailToken(dbaccount.As(ctx, user.ID), uuid.MustParse(user.ID), tokenHash, "reset",
			time.Now().Add(1*time.Hour)); err != nil {
			slog.Error("forgot-password: create email token failed", "error", err)
			return
		}

		if user.Email != nil {
			linkMail.SendResetEmail(user.ID, *user.Email, ResolveEmailLocale(user.Locale), user.Username, token) // raw token, not hash
		}
	}()
}

// ResetPassword handles POST /auth/reset-password.
func (h *Handler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	if req.Token == "" || req.NewPassword == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "token_and_password_required"})
		return
	}
	if len(req.NewPassword) < 10 {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_too_short"})
		return
	}
	if len(req.NewPassword) > 1000 {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_too_long"})
		return
	}

	// HIBP check — always, not just open mode (M12).
	compromised, err := CheckHIBP(req.NewPassword)
	if err != nil {
		slog.Warn("HIBP check failed during password reset", "error", err)
	} else if compromised {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_compromised"})
		return
	}

	// Validate + consume token (single-use, atomic).
	tokenHash := HashToken(req.Token)
	userID, err := h.DB.ConsumeEmailToken(r.Context(), tokenHash, "reset")
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid or expired token"})
		return
	}

	r = r.WithContext(dbaccount.As(r.Context(), userID.String()))

	// Hash new password with Argon2id.
	hash, err := argon2id.CreateHash(req.NewPassword, GetArgon2Params())
	if err != nil {
		slog.Error("hash password failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Update password (also sets password_changed_at and revokes every
	// refresh token).
	if err := h.DB.UpdatePassword(r.Context(), userID.String(), hash); err != nil {
		slog.Error("update password failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	// Clear must_change_password; UpdatePassword already dropped a pending
	// email change.
	if err := h.DB.ClearMustChangePassword(r.Context(), userID.String()); err != nil {
		slog.Error("clear must_change_password after password reset failed", "error", err)
	}

	// Clear login delays.
	if err := h.DB.ClearLoginDelays(r.Context(), userID.String()); err != nil {
		slog.Error("clear login delays after password reset failed", "error", err)
	}

	slog.Info("auth.password_reset", "user_id", userID.String())
	go h.DB.LogAuthEvent(h.shutdownCtx, userID.String(), "password_reset", middleware.ClientIP(r), r.UserAgent(), nil)

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "password_reset"})
}
