package auth

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// ChangeEmail handles POST /auth/change-email (authenticated).
// Initiates the email change flow by sending a verification link to the new address.
// Timing-equalized: DB operations happen in both paths to prevent email enumeration.
func (h *Handler) ChangeEmail(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	userID := middleware.GetUserID(r.Context())
	user, err := h.DB.GetUserByID(r.Context(), userID)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	var req struct {
		NewEmail string `json:"new_email"`
		Password string `json:"password,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	req.NewEmail = strings.ToLower(strings.TrimSpace(req.NewEmail))

	// Password check only if user has a password (not OAuth-only).
	if user.PasswordHash != nil {
		if req.Password == "" {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_required"})
			return
		}
		match, _ := argon2id.ComparePasswordAndHash(req.Password, *user.PasswordHash)
		if !match {
			h.DB.LogAuthEvent(r.Context(), userID, "password_verification_failed",
				middleware.ClientIP(r), r.UserAgent(), map[string]string{"context": "change_email"})
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "wrong_password"})
			return
		}
	}

	if _, err := mail.ParseAddress(req.NewEmail); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_email"})
		return
	}

	if !h.Mailer.IsConfigured() {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "smtp_not_configured"})
		return
	}
	linkMail, err := h.Mailer.prepareLinkEmail()
	if err != nil {
		w.Header().Set("Retry-After", "5")
		httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
		return
	}

	// Timing-equalization: do DB ops in BOTH paths to prevent enumeration.
	exists, _ := h.DB.CheckEmailCollision(r.Context(), req.NewEmail)

	if err := h.DB.SetPendingEmail(r.Context(), userID, req.NewEmail, middleware.GetSessionGeneration(r.Context())); err != nil {
		if credentialRefused(err) {
			httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "session_expired"})
			return
		}
		slog.Error("change-email: set pending_email failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	token, err := GenerateToken()
	if err != nil {
		slog.Error("change-email: generate token failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	if err := h.DB.CreateEmailToken(r.Context(), uuid.MustParse(userID),
		HashToken(token), "email_change", time.Now().Add(24*time.Hour)); err != nil {
		slog.Error("change-email: create email token failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	if !exists {
		// Send verification to the NEW email address.
		h.later(func() {
			linkMail.SendChangeEmailVerification(userID, req.NewEmail, ResolveEmailLocale(user.Locale), user.Username, token)
		})
	}
	// Silent drop if email collision — timing equalized, token expires in 24h.

	h.logEvent(userID, "email_change_requested",
		middleware.ClientIP(r), r.UserAgent(), nil)

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "verification_email_sent"})
}

// ConfirmEmailChange handles POST /auth/confirm-email-change (public, token-based).
// Consumes the email_change token and updates the user's email address.
func (h *Handler) ConfirmEmailChange(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	// Consume the token, apply the change and end the sessions in one
	// transaction (single-use, atomic).
	userID, changed, err := h.DB.ConfirmEmailChange(r.Context(), HashToken(req.Token))
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_or_expired_token"})
		return
	}
	if errors.Is(err, database.ErrEmailChangeConflict) || (err == nil && !changed) {
		httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"error": "email_change_expired"})
		return
	}
	if err != nil {
		slog.Error("confirm-email-change: update email failed", "user_id", userID, "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}

	h.logEvent(userID.String(), "email_changed",
		middleware.ClientIP(r), r.UserAgent(), nil)

	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "email_changed"})
}
