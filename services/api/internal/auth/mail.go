package auth

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/textproto"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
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
	// smtpOptions are added to those of every SMTP client. Only tests set them.
	smtpOptions []gomail.Option
}

// NewMailer creates a mailer backed by the SettingsStore.
func NewMailer(s *settings.SettingsStore) *Mailer {
	return &Mailer{settings: s, templates: NewEmailTemplateStore(nil)}
}

// NewMailerWithDB creates a mailer that persists outgoing email jobs to the DB.
// Without a key to encrypt them, mails are sent directly; with only previous keys
// the mails already in the queue still go out.
func NewMailerWithDB(db *database.DB, s *settings.SettingsStore, secrets *secretstore.Ring) *Mailer {
	m := &Mailer{
		settings:  s,
		templates: NewEmailTemplateStore(db),
	}
	if secrets.CanOpen() {
		m.outbox = NewEmailOutboxStore(db, secrets)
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
	return m.sendRaw(ctx, to, rendered.Subject, string(key), rendered.HTMLBody, rendered.TextBody)
}

// linkMailer carries the validated destination through account mutation and
// queueing. It must not re-read app.url after the caller has changed account state.
type linkMailer struct {
	mailer  *Mailer
	appURL  string
	appName string
}

func (m *Mailer) prepareLinkEmail() (*linkMailer, error) {
	if m == nil {
		return nil, fmt.Errorf("mailer unavailable")
	}
	frontendURL, err := m.settings.AppURL()
	if err != nil {
		return nil, err
	}
	return &linkMailer{mailer: m, appURL: frontendURL, appName: m.settings.Get("app.name").Value}, nil
}

func (m *linkMailer) payload(username, token, path string) map[string]string {
	return map[string]string{
		"AppName":   m.appName,
		"AppURL":    m.appURL,
		"Username":  username,
		"ActionURL": fmt.Sprintf("%s%s?token=%s", m.appURL, path, token),
	}
}

// SendVerificationEmail queues an email verification link.
func (m *linkMailer) SendVerificationEmail(userID, to string, locale EmailLocale, username, token string) {
	m.mailer.sendOrEnqueue(userID, to, locale, EmailTemplateVerification, time.Now().Add(emailVerificationTTL), m.payload(username, token, "/verify-email"))
}

// SendResetEmail queues a password reset link.
func (m *linkMailer) SendResetEmail(userID, to string, locale EmailLocale, username, token string) {
	m.mailer.sendOrEnqueue(userID, to, locale, EmailTemplatePasswordReset, time.Now().Add(passwordResetEmailTTL), m.payload(username, token, "/reset-password"))
}

// SendInviteEmail queues an invitation to choose an initial password.
func (m *linkMailer) SendInviteEmail(userID, to string, locale EmailLocale, username, token string) {
	m.mailer.sendOrEnqueue(userID, to, locale, EmailTemplateInviteUser, time.Now().Add(inviteEmailTTL), m.payload(username, token, "/reset-password"))
}

// SendChangeEmailVerification queues a verification link to the new address.
func (m *linkMailer) SendChangeEmailVerification(userID, to string, locale EmailLocale, username, token string) {
	m.mailer.sendOrEnqueue(userID, to, locale, EmailTemplateChangeEmail, time.Now().Add(emailChangeEmailTTL), m.payload(username, token, "/confirm-email-change"))
}

// SendDeletionEmail queues an account deletion confirmation with a cancel link.
func (m *linkMailer) SendDeletionEmail(userID, to string, locale EmailLocale, username, cancelToken string) {
	m.mailer.sendOrEnqueue(userID, to, locale, EmailTemplateAccountDeletion, time.Now().Add(accountDeletionEmailTTL), m.payload(username, cancelToken, "/cancel-deletion"))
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
	ctx := dbaccount.System(context.Background(), dbaccount.Jobs)
	if m.outbox != nil && m.outbox.secrets.CanSeal() {
		if _, err := m.outbox.Enqueue(ctx, EmailJob{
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
	dbaccount.Go(ctx, func(ctx context.Context) {
		if err := m.sendTemplate(ctx, to, templateKey, locale, payload); err != nil {
			slog.Error("send email failed", "to", to, "template", templateKey, "error", err)
		}
	})
}

func (m *Mailer) sendTemplate(ctx context.Context, to string, templateKey EmailTemplateKey, locale EmailLocale, payload map[string]string) error {
	if !m.IsConfigured() {
		return fmt.Errorf("SMTP not configured")
	}
	rendered, err := m.templates.Render(ctx, templateKey, locale, payload)
	if err != nil {
		return err
	}
	return m.sendRaw(ctx, to, rendered.Subject, string(templateKey), rendered.HTMLBody, rendered.TextBody)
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
	ctx := context.Background()
	rendered, err := m.templates.Render(ctx, EmailTemplateTest, locale, map[string]string{
		"AppName":  appName,
		"AppURL":   frontendURL,
		"Username": username,
	})
	if err != nil {
		return err
	}
	return m.sendRaw(ctx, to, rendered.Subject, string(EmailTemplateTest), rendered.HTMLBody, rendered.TextBody)
}

// smtpAuthMethods returns the preferred sign-in methods. The client takes the
// first one the server offers. When it offers none of them, the client picks
// another one it supports.
//
// PLAIN and LOGIN send the password readably, and what the other methods send can
// be used to guess it. So without TLS there is a sign-in only on this machine or
// when an administrator allowed it: EmailDeliveryConfig refuses other settings.
// Then methods that hide the password go first.
func smtpAuthMethods(cfg settings.SMTPDeliveryConfig) []gomail.SMTPAuthType {
	if cfg.SignsInUnencrypted() {
		return []gomail.SMTPAuthType{
			gomail.SMTPAuthSCRAMSHA256, gomail.SMTPAuthSCRAMSHA1, gomail.SMTPAuthCramMD5,
			gomail.SMTPAuthPlainNoEnc, gomail.SMTPAuthLoginNoEnc,
		}
	}
	return []gomail.SMTPAuthType{gomail.SMTPAuthPlain, gomail.SMTPAuthLogin}
}

// smtpTimeout bounds each phase of the conversation with the mail server: the
// connection, the greeting, the sign-in, and the mail with the goodbye.
const smtpTimeout = 5 * time.Second

// deliver hands the mail to the server. Cancelling ctx ends it before the mail
// begins; a mail that is being handed over is finished.
func deliver(ctx context.Context, client *gomail.Client, msg *gomail.Msg) error {
	conn, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	// The server has accepted or refused the mail by then, so an error here, for
	// example when it closes the connection first, is no reason to send it again.
	defer func() { _ = client.CloseWithSMTPClient(conn) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	return client.SendWithSMTPClient(conn, msg)
}

// refusedForGood reports whether the server answered with a permanent error
// (5xx), such as a wrong password or an unknown recipient.
func refusedForGood(err error) bool {
	if e, ok := errors.AsType[*gomail.SendError](err); ok {
		return e.ErrorCode() >= 500
	}
	e, ok := errors.AsType[*textproto.Error](err)
	return ok && e.Code >= 500
}

// sendRaw creates an SMTP client and dispatches the message.
// Retries up to 2 times on transient errors (1s, 3s backoff). Repeating a
// permanent one at once does not help, and wrong passwords can lock the account.
// Cancelling ctx ends the retries, see deliver.
func (m *Mailer) sendRaw(ctx context.Context, to, subject, templateName, htmlBody, textBody string) error {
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

	opts := []gomail.Option{
		gomail.WithPort(cfg.Port),
		gomail.WithTimeout(smtpTimeout),
		// Each connection carries one mail. These commands would only extend its time.
		gomail.WithoutNoop(),
		gomail.WithoutRset(),
	}
	switch cfg.TLSMode {
	case "ssl":
		// Implicit TLS (port 465), without STARTTLS.
		opts = append(opts, gomail.WithSSL())
	case "none":
		opts = append(opts, gomail.WithTLSPolicy(gomail.NoTLS))
	default: // "starttls"
		// WithTLSPortPolicy would replace port 25 by 587.
		opts = append(opts, gomail.WithTLSPolicy(gomail.TLSMandatory))
	}
	// Relays without a sign-in reject one, so there is none without credentials.
	if cfg.HasAuth {
		opts = append(opts,
			gomail.WithOpportunisticSMTPAuth(smtpAuthMethods(cfg)...),
			gomail.WithUsername(cfg.Username),
			gomail.WithPassword(cfg.Password),
		)
	}
	opts = append(opts, m.smtpOptions...)

	const maxAttempts = 3
	backoff := 1 * time.Second
	var lastErr error

	for attempt := range maxAttempts {
		client, err := gomail.NewClient(cfg.Host, opts...)
		if err != nil {
			return fmt.Errorf("create client: %w", err)
		}
		if err := deliver(ctx, client, msg); err != nil {
			lastErr = err
			if refusedForGood(err) {
				return fmt.Errorf("refused by the mail server: %w", err)
			}
			if attempt < maxAttempts-1 {
				slog.Warn("email send failed, retrying",
					"template", templateName, "to", to,
					"attempt", attempt+1, "backoff", backoff, "error", err)
				select {
				case <-ctx.Done():
					return fmt.Errorf("dial and send (interrupted after %d attempts): %w", attempt+1, lastErr)
				case <-time.After(backoff):
				}
				backoff *= 3
				continue
			}
		} else {
			return nil
		}
	}
	return fmt.Errorf("dial and send (after %d attempts): %w", maxAttempts, lastErr)
}
