package auth

import (
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/alexedwards/argon2id"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// AdminCreateUserRequest is the request body for POST /admin/users.
type AdminCreateUserRequest struct {
	Email    string  `json:"email"`
	Username string  `json:"username"`
	Password *string `json:"password,omitempty"`
}

// AdminCreateUser handles POST /admin/users — create a user with a temporary
// password (must_change_password=true) or invite via email (no password, sends
// a reset-password link).
func (h *Handler) AdminCreateUser(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)

	var req AdminCreateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	// Normalize.
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	req.Username = strings.TrimSpace(req.Username)

	// Validate email format.
	if _, err := mail.ParseAddress(req.Email); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_email"})
		return
	}

	// Validate username (shared rules).
	if errKey := ValidateUsername(req.Username); errKey != "" {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": errKey})
		return
	}

	// Email collision — 200+status, not 409 (project convention).
	exists, err := h.DB.CheckEmailCollision(r.Context(), req.Email)
	if err != nil {
		slog.Error("admin create user: check email collision failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if exists {
		httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "email_exists"})
		return
	}

	adminID := middleware.GetUserID(r.Context())
	ip := middleware.ClientIP(r)

	if req.Password != nil {
		// Direct creation with temporary password.
		if len(*req.Password) < 10 {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_too_short"})
			return
		}
		if len(*req.Password) > 1000 {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_too_long"})
			return
		}

		// HIBP check.
		compromised, hibpErr := CheckHIBP(*req.Password)
		if hibpErr != nil {
			slog.Warn("admin create user: HIBP check failed", "error", hibpErr)
			// Don't block on HIBP failure.
		} else if compromised {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "password_compromised"})
			return
		}

		hash, hashErr := argon2id.CreateHash(*req.Password, GetArgon2Params())
		if hashErr != nil {
			slog.Error("admin create user: hash password failed", "error", hashErr)
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return
		}

		user, createErr := h.DB.CreateAdminPasswordUserSeeded(r.Context(),
			req.Email, req.Username, hash, net.ParseIP(ip), h.seedSystemArtifactsTx)
		if createErr != nil {
			slog.Error("admin create user: create with password failed", "error", createErr)
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "admin_create_failed"})
			return
		}

		go h.DB.LogAuthEvent(h.shutdownCtx, adminID, "admin_create_user", ip, r.UserAgent(),
			map[string]string{"target_email": req.Email, "method": "password"})
		slog.Info("admin created user with password", "admin_id", adminID, "target_email", req.Email)
		httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]any{"user": user, "must_change_password": true})
	} else {
		// Invite via email — requires SMTP.
		if !h.Mailer.IsConfigured() {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{
				"error":   "smtp_required_for_invite",
				"message": "Ohne SMTP muss ein temporaeres Passwort gesetzt werden",
			})
			return
		}

		linkMail, err := h.Mailer.prepareLinkEmail()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			httputil.WriteJSONNoCache(w, http.StatusServiceUnavailable, map[string]string{"error": "configuration_unavailable"})
			return
		}
		token, tokenErr := GenerateToken()
		if tokenErr != nil {
			slog.Error("admin create user: generate invite token failed", "error", tokenErr)
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
			return
		}

		user, createErr := h.DB.CreateInvitedUserSeeded(r.Context(),
			req.Email, req.Username, "admin_invite", net.ParseIP(ip), true,
			HashToken(token), time.Now().Add(24*time.Hour), h.seedSystemArtifactsTx)
		if createErr != nil {
			slog.Error("admin create user: create invite user failed", "error", createErr)
			httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "admin_create_failed"})
			return
		}

		// The invited person has not chosen a language yet, so the invitation
		// goes out in the default email language.
		go linkMail.SendInviteEmail(user.ID, req.Email, DefaultEmailLocale, req.Username, token)

		go h.DB.LogAuthEvent(h.shutdownCtx, adminID, "admin_create_user", ip, r.UserAgent(),
			map[string]string{"target_email": req.Email, "method": "invite"})
		slog.Info("admin invited user via email", "admin_id", adminID, "target_email", req.Email)
		httputil.WriteJSONNoCache(w, http.StatusCreated, map[string]any{"user": user, "invite_sent": true})
	}
}
