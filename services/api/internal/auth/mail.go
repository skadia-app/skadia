package auth

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

//go:embed templates/*/*.html templates/*/*.txt
var templateFS embed.FS

const (
	emailVerificationTTL    = 24 * time.Hour
	passwordResetEmailTTL   = time.Hour
	inviteEmailTTL          = 24 * time.Hour
	emailChangeEmailTTL     = 24 * time.Hour
	accountDeletionEmailTTL = 30 * 24 * time.Hour
	adminApprovalEmailTTL   = 24 * time.Hour
)

// Mailer handles sending auth-related emails.
type Mailer struct {
	settings   *settings.SettingsStore
	templates  *EmailTemplateStore
	outbox     *EmailOutboxStore
	deliverRaw func(to, subject, templateName, htmlBody, textBody string) error
}

// NewMailer creates a mailer backed by the SettingsStore.
func NewMailer(s *settings.SettingsStore) *Mailer {
	return &Mailer{settings: s, templates: NewEmailTemplateStore(nil)}
}

// NewMailerWithDB creates a mailer that persists outgoing email jobs to the DB.
func NewMailerWithDB(db *database.DB, s *settings.SettingsStore, outboxEncryptionKey ...string) *Mailer {
	key := ""
	if len(outboxEncryptionKey) > 0 {
		key = outboxEncryptionKey[0]
	}
	m := &Mailer{
		settings:  s,
		templates: NewEmailTemplateStore(db),
	}
	if key != "" {
		m.outbox = NewEmailOutboxStore(db, key)
	}
	return m
}

func (m *Mailer) SetDeliverRawForTest(fn func(to, subject, templateName, htmlBody, textBody string) error) {
	m.deliverRaw = fn
}

// IsConfigured returns true if SMTP is complete enough to send email.
func (m *Mailer) IsConfigured() bool {
	return m != nil && m.settings.EmailDeliveryConfigured()
}

func (m *Mailer) HasOutbox() bool {
	return m != nil && m.outbox != nil
}

// GetEmailTemplate returns the template recipients in locale receive, plus the
// list of languages that have an admin override for key.
func (m *Mailer) GetEmailTemplate(ctx context.Context, key EmailTemplateKey, locale EmailLocale) (EmailTemplate, error) {
	tpl, err := m.templates.GetEffective(ctx, key, locale)
	if err != nil {
		return EmailTemplate{}, err
	}
	overrides, err := m.templates.OverrideLocales(ctx, key)
	if err != nil {
		return EmailTemplate{}, err
	}
	tpl.OverrideLocales = overrides
	return tpl, nil
}

// ListEmailTemplates returns every template as recipients in locale receive
// it, each with the languages that have an admin override.
func (m *Mailer) ListEmailTemplates(ctx context.Context, locale EmailLocale) ([]EmailTemplate, error) {
	overrides, err := m.templates.OverrideLocalesByKey(ctx)
	if err != nil {
		return nil, err
	}
	keys := EmailTemplateKeys()
	items := make([]EmailTemplate, 0, len(keys))
	for _, key := range keys {
		tpl, err := m.templates.GetEffective(ctx, key, locale)
		if err != nil {
			return nil, err
		}
		tpl.OverrideLocales = overrides[key]
		items = append(items, tpl)
	}
	return items, nil
}

func (m *Mailer) SaveEmailTemplate(ctx context.Context, key EmailTemplateKey, locale EmailLocale, input EmailTemplateOverride, adminID string) error {
	return m.templates.SaveOverride(ctx, key, locale, input, adminID)
}

func (m *Mailer) ResetEmailTemplate(ctx context.Context, key EmailTemplateKey, locale EmailLocale) error {
	return m.templates.ResetOverride(ctx, key, locale)
}

func (m *Mailer) PreviewEmailTemplate(ctx context.Context, key EmailTemplateKey, locale EmailLocale, payload map[string]string) (RenderedEmail, error) {
	return m.templates.Render(ctx, key, locale, payload)
}

func (m *Mailer) PreviewEmailTemplateOverride(key EmailTemplateKey, input EmailTemplateOverride, payload map[string]string) (RenderedEmail, error) {
	return RenderEmailTemplateOverride(key, input, payload)
}

func (m *Mailer) SamplePayload(key EmailTemplateKey) map[string]string {
	payload, _ := m.samplePayload(key)
	return payload
}

func (m *Mailer) samplePayload(key EmailTemplateKey) (map[string]string, error) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		return nil, err
	}
	return EmailTemplateSamplePayload(key, m.settings.Get("app.name").Value, frontendURL), nil
}

// SendTemplateTestEmail sends the effective template for locale with sample
// data to the requesting admin.
func (m *Mailer) SendTemplateTestEmail(ctx context.Context, key EmailTemplateKey, locale EmailLocale, to, username string) error {
	payload, err := m.samplePayload(key)
	if err != nil {
		return err
	}
	payload["Username"] = username
	rendered, err := m.templates.Render(ctx, key, locale, payload)
	if err != nil {
		return err
	}
	return m.sendRaw(to, rendered.Subject, string(key), rendered.HTMLBody, rendered.TextBody)
}

// SendVerificationEmail sends an email verification link asynchronously.
func (m *Mailer) SendVerificationEmail(userID, to string, locale EmailLocale, username, token string) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		slog.Warn("email not queued: application URL unavailable")
		return
	}
	m.sendOrEnqueue(userID, to, locale, EmailTemplateVerification, time.Now().Add(emailVerificationTTL), map[string]string{
		"AppName":   m.settings.Get("app.name").Value,
		"AppURL":    frontendURL,
		"Username":  username,
		"ActionURL": fmt.Sprintf("%s/verify-email?token=%s", frontendURL, token),
	})
}

// SendResetEmail sends a password reset link asynchronously.
func (m *Mailer) SendResetEmail(userID, to string, locale EmailLocale, username, token string) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		slog.Warn("email not queued: application URL unavailable")
		return
	}
	m.sendOrEnqueue(userID, to, locale, EmailTemplatePasswordReset, time.Now().Add(passwordResetEmailTTL), map[string]string{
		"AppName":   m.settings.Get("app.name").Value,
		"AppURL":    frontendURL,
		"Username":  username,
		"ActionURL": fmt.Sprintf("%s/reset-password?token=%s", frontendURL, token),
	})
}

// SendInviteEmail sends an invite email with a reset-password link so the
// invited user can set their initial password. Called asynchronously.
func (m *Mailer) SendInviteEmail(userID, to string, locale EmailLocale, username, token string) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		slog.Warn("email not queued: application URL unavailable")
		return
	}
	m.sendOrEnqueue(userID, to, locale, EmailTemplateInviteUser, time.Now().Add(inviteEmailTTL), map[string]string{
		"AppName":   m.settings.Get("app.name").Value,
		"AppURL":    frontendURL,
		"Username":  username,
		"ActionURL": fmt.Sprintf("%s/reset-password?token=%s", frontendURL, token),
	})
}

// SendChangeEmailVerification sends a verification link for an email change request.
// The link is sent to the NEW email address (not the old one).
// Called synchronously — the caller wraps in a goroutine.
func (m *Mailer) SendChangeEmailVerification(userID, to string, locale EmailLocale, username, token string) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		slog.Warn("email not queued: application URL unavailable")
		return
	}
	m.sendOrEnqueue(userID, to, locale, EmailTemplateChangeEmail, time.Now().Add(emailChangeEmailTTL), map[string]string{
		"AppName":   m.settings.Get("app.name").Value,
		"AppURL":    frontendURL,
		"Username":  username,
		"ActionURL": fmt.Sprintf("%s/confirm-email-change?token=%s", frontendURL, token),
	})
}

// SendDeletionEmail sends an account deletion confirmation with a cancel link.
// Called asynchronously via goroutine by the caller.
func (m *Mailer) SendDeletionEmail(userID, to string, locale EmailLocale, username, cancelToken string) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		slog.Warn("email not queued: application URL unavailable")
		return
	}
	m.sendOrEnqueue(userID, to, locale, EmailTemplateAccountDeletion, time.Now().Add(accountDeletionEmailTTL), map[string]string{
		"AppName":   m.settings.Get("app.name").Value,
		"AppURL":    frontendURL,
		"Username":  username,
		"ActionURL": fmt.Sprintf("%s/cancel-deletion?token=%s", frontendURL, cancelToken),
	})
}

// SendAdminApprovalNeeded notifies an admin that a new registration is pending
// approval. to and locale belong to the admin; userID is the pending user.
func (m *Mailer) SendAdminApprovalNeeded(userID, to string, locale EmailLocale, newUsername, newEmail string) {
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		slog.Warn("email not queued: application URL unavailable")
		return
	}
	m.sendOrEnqueue(userID, to, locale, EmailTemplateAdminApprovalNeeded, time.Now().Add(adminApprovalEmailTTL), map[string]string{
		"AppName":  m.settings.Get("app.name").Value,
		"AppURL":   frontendURL,
		"Username": newUsername,
		"Email":    newEmail,
		"AdminURL": fmt.Sprintf("%s/admin/users", frontendURL),
	})
}

func (m *Mailer) sendOrEnqueue(userID, to string, locale EmailLocale, templateKey EmailTemplateKey, expiresAt time.Time, payload map[string]string) {
	if !m.IsConfigured() {
		slog.Warn("email not queued: SMTP not configured", "to", to, "template", templateKey)
		return
	}
	locale = ResolveEmailLocale(string(locale))
	if m.outbox != nil {
		if _, err := m.outbox.Enqueue(context.Background(), EmailJob{
			UserID:      userID,
			TemplateKey: templateKey,
			Locale:      locale,
			Recipient:   to,
			Payload:     payload,
			ExpiresAt:   expiresAt,
		}); err != nil {
			slog.Error("enqueue email failed", "to", to, "template", templateKey, "error", err)
		}
		return
	}
	go func() {
		if err := m.sendTemplate(to, templateKey, locale, payload); err != nil {
			slog.Error("send email failed", "to", to, "template", templateKey, "error", err)
		}
	}()
}

func (m *Mailer) sendTemplate(to string, templateKey EmailTemplateKey, locale EmailLocale, payload map[string]string) error {
	if !m.IsConfigured() {
		return fmt.Errorf("SMTP not configured")
	}
	rendered, err := m.templates.Render(context.Background(), templateKey, locale, payload)
	if err != nil {
		return err
	}
	return m.sendRaw(to, rendered.Subject, string(templateKey), rendered.HTMLBody, rendered.TextBody)
}

// SendTestEmail sends a test email synchronously and returns any error
// so the caller (admin endpoint) can report it to the frontend.
func (m *Mailer) SendTestEmail(to string, locale EmailLocale, username string) error {
	if !m.IsConfigured() {
		return fmt.Errorf("SMTP not configured")
	}
	appName := m.settings.Get("app.name").Value
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		return err
	}
	rendered, err := m.templates.Render(context.Background(), EmailTemplateTest, locale, map[string]string{
		"AppName":  appName,
		"AppURL":   frontendURL,
		"Username": username,
	})
	if err != nil {
		return err
	}
	return m.sendRaw(to, rendered.Subject, string(EmailTemplateTest), rendered.HTMLBody, rendered.TextBody)
}

// sendRaw creates an SMTP client and dispatches the message.
// Retries up to 2 times on transient dial/send errors (1s, 3s backoff).
func (m *Mailer) sendRaw(to, subject, templateName, htmlBody, textBody string) error {
	if m.deliverRaw != nil {
		return m.deliverRaw(to, subject, templateName, htmlBody, textBody)
	}

	cfg, ok := m.settings.EmailDeliveryConfig()
	if !ok {
		return fmt.Errorf("SMTP not configured")
	}

	msg := gomail.NewMsg()
	if err := msg.From(cfg.From); err != nil {
		return fmt.Errorf("set from: %w", err)
	}
	if err := msg.To(to); err != nil {
		return fmt.Errorf("set to: %w", err)
	}
	msg.Subject(subject)
	msg.SetBodyString(gomail.TypeTextHTML, htmlBody)
	msg.AddAlternativeString(gomail.TypeTextPlain, textBody)

	// Build client options based on TLS mode.
	opts := []gomail.Option{
		gomail.WithPort(cfg.Port),
		gomail.WithTimeout(5 * time.Second),
	}

	// Only enable SMTP auth when credentials are provided.
	// Relay servers without auth would reject an unsolicited PLAIN attempt.
	if cfg.HasAuth {
		opts = append(opts,
			gomail.WithSMTPAuth(gomail.SMTPAuthPlain),
			gomail.WithUsername(cfg.Username),
			gomail.WithPassword(cfg.Password),
		)
	}

	switch cfg.TLSMode {
	case "ssl":
		// Implicit SSL/TLS (port 465) — direct TLS connection, no STARTTLS negotiation.
		opts = append(opts, gomail.WithSSL())
	case "none":
		opts = append(opts, gomail.WithTLSPortPolicy(gomail.NoTLS))
	default: // "starttls"
		opts = append(opts, gomail.WithTLSPortPolicy(gomail.TLSMandatory))
	}

	const maxAttempts = 3
	backoff := 1 * time.Second
	var lastErr error

	for attempt := range maxAttempts {
		client, err := gomail.NewClient(cfg.Host, opts...)
		if err != nil {
			return fmt.Errorf("create client: %w", err)
		}
		if err := client.DialAndSend(msg); err != nil {
			lastErr = err
			if attempt < maxAttempts-1 {
				slog.Warn("email send failed, retrying",
					"template", templateName, "to", to,
					"attempt", attempt+1, "backoff", backoff, "error", err)
				time.Sleep(backoff)
				backoff *= 3
				continue
			}
		} else {
			return nil
		}
	}
	return fmt.Errorf("dial and send (after %d attempts): %w", maxAttempts, lastErr)
}
