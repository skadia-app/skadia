package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"slices"
	"strings"
	texttemplate "text/template"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

type EmailTemplateKey string

const (
	EmailTemplateVerification        EmailTemplateKey = "verify_email"
	EmailTemplatePasswordReset       EmailTemplateKey = "reset_password"
	EmailTemplateInviteUser          EmailTemplateKey = "invite_user"
	EmailTemplateChangeEmail         EmailTemplateKey = "change_email"
	EmailTemplateAccountDeletion     EmailTemplateKey = "account_deletion"
	EmailTemplateAdminApprovalNeeded EmailTemplateKey = "admin_approval_needed"
	EmailTemplateTest                EmailTemplateKey = "test_email"
)

var (
	ErrEmailTemplateUnknown    = errors.New("unknown email template")
	ErrEmailTemplateValidation = errors.New("email template validation error")
	ErrEmailTemplateDisabled   = errors.New("email template disabled")
)

const maxEmailTemplateFieldBytes = 64 * 1024

type EmailTemplateDefinition struct {
	Key EmailTemplateKey
	// DefaultSubjects holds the built-in subject per language. A language
	// without an entry falls back to DefaultEmailLocale.
	DefaultSubjects map[EmailLocale]string
	// BaseName is the file name of the built-in bodies below
	// templates/<locale>/ (BaseName.html and BaseName.txt).
	BaseName  string
	Variables []string
}

type EmailTemplate struct {
	Key EmailTemplateKey `json:"key"`
	// Locale is the language this template is used for.
	Locale    EmailLocale `json:"locale"`
	Subject   string      `json:"subject"`
	HTML      string      `json:"html"`
	Text      string      `json:"text"`
	Enabled   bool        `json:"enabled"`
	Source    string      `json:"source"`
	UpdatedAt *time.Time  `json:"updated_at,omitempty"`
	// OverrideLocales lists every language with an admin override for this
	// key. Only filled by the admin API (always a list there); nil elsewhere.
	OverrideLocales []EmailLocale `json:"override_locales"`
}

type EmailTemplateOverride struct {
	Subject string `json:"subject"`
	HTML    string `json:"html"`
	Text    string `json:"text"`
	Enabled bool   `json:"enabled"`
}

type RenderedEmail struct {
	Subject  string `json:"subject"`
	HTMLBody string `json:"html"`
	TextBody string `json:"text"`
}

type EmailTemplateStore struct {
	db *database.DB
	// defaults holds the built-in bodies (templates/<locale>/<base>.{html,txt}).
	defaults fs.FS
}

func NewEmailTemplateStore(db *database.DB) *EmailTemplateStore {
	return &EmailTemplateStore{db: db, defaults: templateFS}
}

func ParseEmailTemplateKey(raw string) (EmailTemplateKey, error) {
	key := EmailTemplateKey(raw)
	if _, ok := emailTemplateRegistry[key]; !ok {
		return "", fmt.Errorf("%w: %s", ErrEmailTemplateUnknown, raw)
	}
	return key, nil
}

func EmailTemplateKeys() []EmailTemplateKey {
	keys := make([]EmailTemplateKey, 0, len(emailTemplateRegistry))
	for key := range emailTemplateRegistry {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func EmailTemplateSamplePayload(key EmailTemplateKey, appName, appURL string) map[string]string {
	payload := map[string]string{
		"AppName":   appName,
		"AppURL":    appURL,
		"Username":  "max",
		"ActionURL": strings.TrimRight(appURL, "/") + "/example-email-action?token=sample",
		"Email":     "user@example.test",
		"AdminURL":  strings.TrimRight(appURL, "/") + "/admin/users",
	}
	if def, ok := emailTemplateRegistry[key]; ok {
		filtered := make(map[string]string, len(def.Variables))
		for _, variable := range def.Variables {
			filtered[variable] = payload[variable]
		}
		return filtered
	}
	return payload
}

var emailTemplateRegistry = map[EmailTemplateKey]EmailTemplateDefinition{
	EmailTemplateVerification: {
		Key: EmailTemplateVerification,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] E-Mail verifizieren",
			"en": "[{{.AppName}}] Verify your email address",
			"fr": "[{{.AppName}}] Vérifie ton adresse e-mail",
			"it": "[{{.AppName}}] Verifica il tuo indirizzo e-mail",
			"es": "[{{.AppName}}] Verifica tu dirección de correo electrónico",
		},
		BaseName:  "verify_email",
		Variables: []string{"AppName", "AppURL", "Username", "ActionURL"},
	},
	EmailTemplatePasswordReset: {
		Key: EmailTemplatePasswordReset,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] Passwort zurücksetzen",
			"en": "[{{.AppName}}] Reset your password",
			"fr": "[{{.AppName}}] Réinitialise ton mot de passe",
			"it": "[{{.AppName}}] Reimposta la tua password",
			"es": "[{{.AppName}}] Restablece tu contraseña",
		},
		BaseName:  "reset_password",
		Variables: []string{"AppName", "AppURL", "Username", "ActionURL"},
	},
	EmailTemplateInviteUser: {
		Key: EmailTemplateInviteUser,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] Einladung — Konto einrichten",
			"en": "[{{.AppName}}] Invitation — set up your account",
			"fr": "[{{.AppName}}] Invitation — configure ton compte",
			"it": "[{{.AppName}}] Invito — configura il tuo account",
			"es": "[{{.AppName}}] Invitación — configura tu cuenta",
		},
		BaseName:  "invite_user",
		Variables: []string{"AppName", "AppURL", "Username", "ActionURL"},
	},
	EmailTemplateChangeEmail: {
		Key: EmailTemplateChangeEmail,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] E-Mail-Adresse bestätigen",
			"en": "[{{.AppName}}] Confirm your email address",
			"fr": "[{{.AppName}}] Confirme ton adresse e-mail",
			"it": "[{{.AppName}}] Conferma il tuo indirizzo e-mail",
			"es": "[{{.AppName}}] Confirma tu dirección de correo electrónico",
		},
		BaseName:  "change_email",
		Variables: []string{"AppName", "AppURL", "Username", "ActionURL"},
	},
	EmailTemplateAccountDeletion: {
		Key: EmailTemplateAccountDeletion,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] Account-Löschung bestätigt",
			"en": "[{{.AppName}}] Account deletion confirmed",
			"fr": "[{{.AppName}}] Suppression du compte confirmée",
			"it": "[{{.AppName}}] Eliminazione dell’account confermata",
			"es": "[{{.AppName}}] Eliminación de la cuenta confirmada",
		},
		BaseName:  "account_deletion",
		Variables: []string{"AppName", "AppURL", "Username", "ActionURL"},
	},
	EmailTemplateAdminApprovalNeeded: {
		Key: EmailTemplateAdminApprovalNeeded,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] Neue Registrierung wartet auf Freigabe",
			"en": "[{{.AppName}}] New registration awaiting approval",
			"fr": "[{{.AppName}}] Nouvelle inscription en attente de validation",
			"it": "[{{.AppName}}] Nuova registrazione in attesa di approvazione",
			"es": "[{{.AppName}}] Nuevo registro pendiente de aprobación",
		},
		BaseName:  "admin_approval_needed",
		Variables: []string{"AppName", "AppURL", "Username", "Email", "AdminURL"},
	},
	EmailTemplateTest: {
		Key: EmailTemplateTest,
		DefaultSubjects: map[EmailLocale]string{
			"de": "[{{.AppName}}] SMTP-Test",
			"en": "[{{.AppName}}] SMTP test",
			"fr": "[{{.AppName}}] Test SMTP",
			"it": "[{{.AppName}}] Test SMTP",
			"es": "[{{.AppName}}] Prueba de SMTP",
		},
		BaseName:  "test_email",
		Variables: []string{"AppName", "AppURL", "Username"},
	},
}

// GetEffective returns the template used for recipients in locale. Resolution
// order: the admin override for exactly that locale, then the built-in default
// in that locale, then the built-in English default. An override in another
// language is never used.
func (s *EmailTemplateStore) GetEffective(ctx context.Context, key EmailTemplateKey, locale EmailLocale) (EmailTemplate, error) {
	def, ok := emailTemplateRegistry[key]
	if !ok {
		return EmailTemplate{}, fmt.Errorf("%w: %s", ErrEmailTemplateUnknown, key)
	}
	locale = ResolveEmailLocale(string(locale))

	if s != nil && s.db != nil {
		var tpl EmailTemplate
		var updatedAt time.Time
		err := s.db.Pool.QueryRow(dbaccount.System(ctx, dbaccount.Settings),
			`SELECT key, subject, html_body, text_body, enabled, updated_at
			   FROM email_templates
			  WHERE key = $1 AND locale = $2`,
			string(key), string(locale),
		).Scan(&tpl.Key, &tpl.Subject, &tpl.HTML, &tpl.Text, &tpl.Enabled, &updatedAt)
		if err == nil {
			tpl.Locale = locale
			tpl.Source = "db"
			tpl.UpdatedAt = &updatedAt
			return tpl, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return EmailTemplate{}, fmt.Errorf("load email template %s/%s: %w", key, locale, err)
		}
	}

	defaults := fs.FS(templateFS)
	if s != nil && s.defaults != nil {
		defaults = s.defaults
	}
	return defaultEmailTemplate(defaults, def, locale)
}

// defaultEmailTemplate loads the built-in template for locale and falls back
// to DefaultEmailLocale when the language has no subject or body files.
func defaultEmailTemplate(defaults fs.FS, def EmailTemplateDefinition, locale EmailLocale) (EmailTemplate, error) {
	tpl, err := readDefaultEmailTemplate(defaults, def, locale)
	if err == nil || locale == DefaultEmailLocale || !errors.Is(err, fs.ErrNotExist) {
		return tpl, err
	}
	tpl, err = readDefaultEmailTemplate(defaults, def, DefaultEmailLocale)
	if err != nil {
		return EmailTemplate{}, err
	}
	// The content is English, but it is what recipients in locale receive.
	tpl.Locale = locale
	return tpl, nil
}

func readDefaultEmailTemplate(defaults fs.FS, def EmailTemplateDefinition, locale EmailLocale) (EmailTemplate, error) {
	subject, ok := def.DefaultSubjects[locale]
	if !ok {
		return EmailTemplate{}, fmt.Errorf("default subject %s/%s: %w", def.Key, locale, fs.ErrNotExist)
	}
	dir := "templates/" + string(locale) + "/"
	htmlBody, err := fs.ReadFile(defaults, dir+def.BaseName+".html")
	if err != nil {
		return EmailTemplate{}, fmt.Errorf("read default html template %s/%s: %w", def.Key, locale, err)
	}
	textBody, err := fs.ReadFile(defaults, dir+def.BaseName+".txt")
	if err != nil {
		return EmailTemplate{}, fmt.Errorf("read default text template %s/%s: %w", def.Key, locale, err)
	}
	return EmailTemplate{
		Key:     def.Key,
		Locale:  locale,
		Subject: subject,
		HTML:    string(htmlBody),
		Text:    string(textBody),
		Enabled: true,
		Source:  "default",
	}, nil
}

// OverrideLocalesByKey returns, for every registered template key, the
// languages that have an admin override, in EmailLocales order. Keys without
// overrides map to an empty list. One query covers all keys.
func (s *EmailTemplateStore) OverrideLocalesByKey(ctx context.Context) (map[EmailTemplateKey][]EmailLocale, error) {
	present := map[EmailTemplateKey]map[EmailLocale]bool{}
	if s != nil && s.db != nil {
		rows, err := s.db.Pool.Query(ctx, `SELECT key, locale FROM email_templates`)
		if err != nil {
			return nil, fmt.Errorf("list email template overrides: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var key, locale string
			if err := rows.Scan(&key, &locale); err != nil {
				return nil, fmt.Errorf("scan email template override: %w", err)
			}
			if present[EmailTemplateKey(key)] == nil {
				present[EmailTemplateKey(key)] = map[EmailLocale]bool{}
			}
			present[EmailTemplateKey(key)][EmailLocale(locale)] = true
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate email template overrides: %w", err)
		}
	}
	out := make(map[EmailTemplateKey][]EmailLocale, len(emailTemplateRegistry))
	for key := range emailTemplateRegistry {
		locales := []EmailLocale{}
		for _, locale := range EmailLocales() {
			if present[key][locale] {
				locales = append(locales, locale)
			}
		}
		out[key] = locales
	}
	return out, nil
}

// OverrideLocales returns the languages that have an admin override for key,
// in EmailLocales order.
func (s *EmailTemplateStore) OverrideLocales(ctx context.Context, key EmailTemplateKey) ([]EmailLocale, error) {
	if _, ok := emailTemplateRegistry[key]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrEmailTemplateUnknown, key)
	}
	out := []EmailLocale{}
	if s == nil || s.db == nil {
		return out, nil
	}
	rows, err := s.db.Pool.Query(ctx, `SELECT locale FROM email_templates WHERE key = $1`, string(key))
	if err != nil {
		return nil, fmt.Errorf("list email template overrides %s: %w", key, err)
	}
	defer rows.Close()
	present := map[EmailLocale]bool{}
	for rows.Next() {
		var locale string
		if err := rows.Scan(&locale); err != nil {
			return nil, fmt.Errorf("scan email template override locale: %w", err)
		}
		present[EmailLocale(locale)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate email template overrides %s: %w", key, err)
	}
	for _, locale := range EmailLocales() {
		if present[locale] {
			out = append(out, locale)
		}
	}
	return out, nil
}

func (s *EmailTemplateStore) SaveOverride(ctx context.Context, key EmailTemplateKey, locale EmailLocale, input EmailTemplateOverride, adminID string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("email template store has no db")
	}
	if err := validateEmailTemplateOverride(key, input); err != nil {
		return err
	}
	if err := requireActionLink(key, input); err != nil {
		return err
	}
	locale, err := ParseEmailLocale(string(locale))
	if err != nil {
		return err
	}

	var adminIDParam any
	if adminID != "" {
		adminIDParam = adminID
	}
	_, err = s.db.Pool.Exec(ctx,
		`INSERT INTO email_templates (key, locale, subject, html_body, text_body, enabled, updated_by, updated_at)
		 VALUES ($1, $7, $2, $3, $4, $5, $6, now())
		 ON CONFLICT (key, locale) DO UPDATE
		   SET subject = EXCLUDED.subject,
		       html_body = EXCLUDED.html_body,
		       text_body = EXCLUDED.text_body,
		       enabled = EXCLUDED.enabled,
		       updated_by = EXCLUDED.updated_by,
		       updated_at = EXCLUDED.updated_at`,
		string(key), input.Subject, input.HTML, input.Text, input.Enabled, adminIDParam, string(locale),
	)
	if err != nil {
		return fmt.Errorf("save email template %s/%s: %w", key, locale, err)
	}
	return nil
}

// ResetOverride removes the admin override for key in locale only; overrides in
// other languages stay.
func (s *EmailTemplateStore) ResetOverride(ctx context.Context, key EmailTemplateKey, locale EmailLocale) error {
	if _, ok := emailTemplateRegistry[key]; !ok {
		return fmt.Errorf("%w: %s", ErrEmailTemplateUnknown, key)
	}
	locale, err := ParseEmailLocale(string(locale))
	if err != nil {
		return err
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("email template store has no db")
	}
	_, err = s.db.Pool.Exec(ctx, `DELETE FROM email_templates WHERE key = $1 AND locale = $2`, string(key), string(locale))
	return err
}

func (s *EmailTemplateStore) Render(ctx context.Context, key EmailTemplateKey, locale EmailLocale, payload map[string]string) (RenderedEmail, error) {
	tpl, err := s.GetEffective(ctx, key, locale)
	if err != nil {
		return RenderedEmail{}, err
	}
	if !tpl.Enabled {
		return RenderedEmail{}, fmt.Errorf("%w: %s", ErrEmailTemplateDisabled, key)
	}

	subject, err := renderTextTemplate(string(key)+".subject", tpl.Subject, payload)
	if err != nil {
		return RenderedEmail{}, err
	}
	htmlBody, err := renderHTMLTemplate(string(key)+".html", tpl.HTML, payload)
	if err != nil {
		return RenderedEmail{}, err
	}
	textBody, err := renderTextTemplate(string(key)+".txt", tpl.Text, payload)
	if err != nil {
		return RenderedEmail{}, err
	}
	return RenderedEmail{Subject: subject, HTMLBody: htmlBody, TextBody: textBody}, nil
}

func RenderEmailTemplateOverride(key EmailTemplateKey, input EmailTemplateOverride, payload map[string]string) (RenderedEmail, error) {
	if err := validateEmailTemplateOverride(key, input); err != nil {
		return RenderedEmail{}, err
	}
	subject, err := renderTextTemplate(string(key)+".subject", input.Subject, payload)
	if err != nil {
		return RenderedEmail{}, err
	}
	htmlBody, err := renderHTMLTemplate(string(key)+".html", input.HTML, payload)
	if err != nil {
		return RenderedEmail{}, err
	}
	textBody, err := renderTextTemplate(string(key)+".txt", input.Text, payload)
	if err != nil {
		return RenderedEmail{}, err
	}
	return RenderedEmail{Subject: subject, HTMLBody: htmlBody, TextBody: textBody}, nil
}

func validateEmailTemplate(key EmailTemplateKey, subject, htmlBody, textBody string) error {
	def, ok := emailTemplateRegistry[key]
	if !ok {
		return fmt.Errorf("%w: %s", ErrEmailTemplateUnknown, key)
	}
	if strings.TrimSpace(subject) == "" || strings.TrimSpace(htmlBody) == "" || strings.TrimSpace(textBody) == "" {
		return fmt.Errorf("%w: subject, html and text must not be empty", ErrEmailTemplateValidation)
	}
	if len(subject) > maxEmailTemplateFieldBytes || len(htmlBody) > maxEmailTemplateFieldBytes || len(textBody) > maxEmailTemplateFieldBytes {
		return fmt.Errorf("%w: subject, html and text must be at most %d bytes each", ErrEmailTemplateValidation, maxEmailTemplateFieldBytes)
	}
	payload := make(map[string]string, len(def.Variables))
	for _, variable := range def.Variables {
		payload[variable] = "sample"
	}
	if _, err := renderTextTemplate(string(key)+".subject", subject, payload); err != nil {
		return fmt.Errorf("%w: subject: %v", ErrEmailTemplateValidation, err)
	}
	if _, err := renderHTMLTemplate(string(key)+".html", htmlBody, payload); err != nil {
		return fmt.Errorf("%w: html: %v", ErrEmailTemplateValidation, err)
	}
	if _, err := renderTextTemplate(string(key)+".txt", textBody, payload); err != nil {
		return fmt.Errorf("%w: text: %v", ErrEmailTemplateValidation, err)
	}
	return nil
}

func validateEmailTemplateOverride(key EmailTemplateKey, input EmailTemplateOverride) error {
	if !input.Enabled {
		return fmt.Errorf("%w: mandatory auth email templates cannot be disabled", ErrEmailTemplateValidation)
	}
	return validateEmailTemplate(key, input.Subject, input.HTML, input.Text)
}

// requireActionLink refuses a template without the link its recipients need. It
// looks at the rendered bodies, because an HTML comment, for example, is dropped.
// Only saving asks for the link: a template stored without it is still sent.
func requireActionLink(key EmailTemplateKey, input EmailTemplateOverride) error {
	if !slices.Contains(emailTemplateRegistry[key].Variables, "ActionURL") {
		return nil
	}
	const link = "https://example.invalid/action-link"
	payload := EmailTemplateSamplePayload(key, "sample", "https://example.invalid")
	payload["ActionURL"] = link
	htmlBody, err := renderHTMLTemplate(string(key)+".html", input.HTML, payload)
	if err != nil {
		return fmt.Errorf("%w: html: %v", ErrEmailTemplateValidation, err)
	}
	textBody, err := renderTextTemplate(string(key)+".txt", input.Text, payload)
	if err != nil {
		return fmt.Errorf("%w: text: %v", ErrEmailTemplateValidation, err)
	}
	if !strings.Contains(htmlBody, link) || !strings.Contains(textBody, link) {
		return fmt.Errorf("%w: html and text must both contain the link {{.ActionURL}}", ErrEmailTemplateValidation)
	}
	return nil
}

func renderTextTemplate(name, body string, payload map[string]string) (string, error) {
	t, err := texttemplate.New(name).Option("missingkey=error").Parse(body)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, payload); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func renderHTMLTemplate(name, body string, payload map[string]string) (string, error) {
	t, err := template.New(name).Option("missingkey=error").Parse(body)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, payload); err != nil {
		return "", err
	}
	return buf.String(), nil
}
