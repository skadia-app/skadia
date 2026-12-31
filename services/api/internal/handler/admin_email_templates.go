package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

const maxEmailTemplateBodyBytes = 256 * 1024

// legacyEmailTemplateLocale is the language the template endpoints address when
// a request carries no ?locale= parameter. Before templates were localized,
// every override replaced the German default and was migrated to a German
// override, so clients that do not know about languages keep editing it.
const legacyEmailTemplateLocale = auth.EmailLocale("de")

func (h *Handler) AdminListEmailTemplates(w http.ResponseWriter, r *http.Request) {
	locale, ok := emailTemplateLocaleFromRequest(w, r, legacyEmailTemplateLocale)
	if !ok {
		return
	}
	items, err := h.Mailer.ListEmailTemplates(r.Context(), locale)
	if err != nil {
		slog.Error("admin list email templates failed", "locale", locale, "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{"templates": items, "locales": auth.EmailLocales()})
}

func (h *Handler) AdminGetEmailTemplate(w http.ResponseWriter, r *http.Request) {
	key, ok := emailTemplateKeyFromRequest(w, r)
	if !ok {
		return
	}
	locale, ok := emailTemplateLocaleFromRequest(w, r, legacyEmailTemplateLocale)
	if !ok {
		return
	}
	tpl, err := h.Mailer.GetEmailTemplate(r.Context(), key, locale)
	if err != nil {
		writeEmailTemplateError(w, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, tpl)
}

func (h *Handler) AdminPutEmailTemplate(w http.ResponseWriter, r *http.Request) {
	key, ok := emailTemplateKeyFromRequest(w, r)
	if !ok {
		return
	}
	locale, ok := emailTemplateLocaleFromRequest(w, r, legacyEmailTemplateLocale)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxEmailTemplateBodyBytes)
	var req auth.EmailTemplateOverride
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeEmailTemplateDecodeError(w, err)
		return
	}
	adminID := middleware.GetUserID(r.Context())
	if err := h.Mailer.SaveEmailTemplate(r.Context(), key, locale, req, adminID); err != nil {
		writeEmailTemplateError(w, err)
		return
	}
	logEmailTemplateAudit(r, h, adminID, "admin_email_template_update", key, locale)
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "saved"})
}

func (h *Handler) AdminPreviewEmailTemplate(w http.ResponseWriter, r *http.Request) {
	key, ok := emailTemplateKeyFromRequest(w, r)
	if !ok {
		return
	}
	locale, ok := emailTemplateLocaleFromRequest(w, r, legacyEmailTemplateLocale)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxEmailTemplateBodyBytes)
	var req struct {
		Payload map[string]string `json:"payload"`
		Subject *string           `json:"subject"`
		HTML    *string           `json:"html"`
		Text    *string           `json:"text"`
		Enabled *bool             `json:"enabled"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeEmailTemplateDecodeError(w, err)
			return
		}
	}
	if req.Payload == nil {
		req.Payload = h.Mailer.SamplePayload(key)
	}
	var rendered auth.RenderedEmail
	var err error
	if req.Subject != nil || req.HTML != nil || req.Text != nil || req.Enabled != nil {
		if req.Subject == nil || req.HTML == nil || req.Text == nil {
			httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		rendered, err = h.Mailer.PreviewEmailTemplateOverride(key, auth.EmailTemplateOverride{
			Subject: *req.Subject,
			HTML:    *req.HTML,
			Text:    *req.Text,
			Enabled: enabled,
		}, req.Payload)
	} else {
		rendered, err = h.Mailer.PreviewEmailTemplate(r.Context(), key, locale, req.Payload)
	}
	if err != nil {
		writeEmailTemplateError(w, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, rendered)
}

func (h *Handler) AdminTestEmailTemplate(w http.ResponseWriter, r *http.Request) {
	key, ok := emailTemplateKeyFromRequest(w, r)
	if !ok {
		return
	}
	// Without ?locale= the test uses the requesting admin's own language.
	requestedLocale, ok := emailTemplateLocaleFromRequest(w, r, "")
	if !ok {
		return
	}
	if !h.Mailer.IsConfigured() {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "smtp_not_configured"})
		return
	}
	adminID := middleware.GetUserID(r.Context())
	if remaining, ok := consumeTestEmailCooldown(r.Context(), h, adminID); !ok {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]any{
			"error":       "rate_limited",
			"retry_after": remaining,
		})
		return
	}
	// An administrator reads the own row as an account.
	admin, err := h.DB.GetUserByID(dbaccount.As(r.Context(), adminID), adminID)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	locale := requestedLocale
	if locale == "" {
		locale = auth.ResolveEmailLocale(admin.Locale)
	}
	if admin.Email == nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "admin_has_no_email"})
		return
	}
	if err := h.Mailer.SendTemplateTestEmail(r.Context(), key, locale, *admin.Email, admin.Username); err != nil {
		slog.Error("admin email template test failed", "key", key, "locale", locale, "admin_id", adminID, "error", err)
		httputil.WriteJSONNoCache(w, http.StatusBadGateway, map[string]string{"error": "smtp_send_failed"})
		return
	}
	logEmailTemplateAudit(r, h, adminID, "admin_email_template_test", key, locale)
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "test_email_sent"})
}

func (h *Handler) AdminResetEmailTemplate(w http.ResponseWriter, r *http.Request) {
	key, ok := emailTemplateKeyFromRequest(w, r)
	if !ok {
		return
	}
	locale, ok := emailTemplateLocaleFromRequest(w, r, legacyEmailTemplateLocale)
	if !ok {
		return
	}
	adminID := middleware.GetUserID(r.Context())
	if err := h.Mailer.ResetEmailTemplate(r.Context(), key, locale); err != nil {
		writeEmailTemplateError(w, err)
		return
	}
	logEmailTemplateAudit(r, h, adminID, "admin_email_template_reset", key, locale)
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]string{"status": "reset"})
}

func logEmailTemplateAudit(r *http.Request, h *Handler, adminID, eventType string, key auth.EmailTemplateKey, locale auth.EmailLocale) {
	if h == nil || h.DB == nil {
		return
	}
	if err := h.DB.LogAuthEventStrict(r.Context(), adminID, eventType,
		middleware.ClientIP(r), r.UserAgent(), map[string]string{"template_key": string(key), "locale": string(locale)}); err != nil {
		slog.Error("admin email template audit failed", "event_type", eventType, "admin_id", adminID, "key", key, "error", err)
	}
}

func writeEmailTemplateDecodeError(w http.ResponseWriter, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request_too_large"})
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
}

func emailTemplateKeyFromRequest(w http.ResponseWriter, r *http.Request) (auth.EmailTemplateKey, bool) {
	key, err := auth.ParseEmailTemplateKey(chi.URLParam(r, "key"))
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "unknown_template"})
		return "", false
	}
	return key, true
}

// emailTemplateLocaleFromRequest reads the optional ?locale= parameter. An
// absent parameter yields fallback; an unsupported value is rejected with 400.
func emailTemplateLocaleFromRequest(w http.ResponseWriter, r *http.Request, fallback auth.EmailLocale) (auth.EmailLocale, bool) {
	raw := r.URL.Query().Get("locale")
	if raw == "" {
		return fallback, true
	}
	locale, err := auth.ParseEmailLocale(raw)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "unsupported_locale"})
		return "", false
	}
	return locale, true
}

func writeEmailTemplateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrEmailLocaleUnsupported):
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "unsupported_locale"})
	case errors.Is(err, auth.ErrEmailTemplateUnknown):
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "unknown_template"})
	case errors.Is(err, auth.ErrEmailTemplateValidation):
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": publicerr.Text(err)})
	default:
		slog.Error("email template endpoint failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
	}
}
