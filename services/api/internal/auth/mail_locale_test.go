package auth

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestResolveEmailLocale(t *testing.T) {
	cases := map[string]EmailLocale{
		"de":    "de",
		"en":    "en",
		"fr":    "fr",
		"it":    "it",
		"es":    "es",
		" FR ":  "fr",
		"de-CH": "de",
		"it_IT": "it",
		"":      DefaultEmailLocale,
		"pt":    DefaultEmailLocale,
		"xx-DE": DefaultEmailLocale,
	}
	for raw, want := range cases {
		if got := ResolveEmailLocale(raw); got != want {
			t.Errorf("ResolveEmailLocale(%q) = %q, want %q", raw, got, want)
		}
	}
	if DefaultEmailLocale != "en" {
		t.Fatalf("DefaultEmailLocale = %q, want en", DefaultEmailLocale)
	}
}

func TestParseEmailLocaleRejectsUnsupported(t *testing.T) {
	for _, raw := range []string{"", "pt", "english"} {
		if _, err := ParseEmailLocale(raw); err == nil {
			t.Errorf("ParseEmailLocale(%q) accepted an unsupported locale", raw)
		}
	}
	if got, err := ParseEmailLocale("es"); err != nil || got != "es" {
		t.Fatalf("ParseEmailLocale(es) = %q, %v", got, err)
	}
}

func TestEmailLocalesMatchUserLocales(t *testing.T) {
	got := EmailLocales()
	if len(got) != len(model.SupportedUserLocales) {
		t.Fatalf("EmailLocales() = %v, want %v", got, model.SupportedUserLocales)
	}
	for i, locale := range model.SupportedUserLocales {
		if string(got[i]) != locale {
			t.Fatalf("EmailLocales()[%d] = %q, want %q", i, got[i], locale)
		}
	}
}

var leftoverTemplateAction = regexp.MustCompile(`\{\{|\}\}`)

// Every email type has a built-in template in every supported language, and
// every placeholder resolves.
func TestEmailDefaultTemplatesRenderInAllLocales(t *testing.T) {
	store := NewEmailTemplateStore(nil)
	ctx := context.Background()
	for _, key := range EmailTemplateKeys() {
		def := emailTemplateRegistry[key]
		for _, locale := range EmailLocales() {
			t.Run(string(key)+"/"+string(locale), func(t *testing.T) {
				if _, ok := def.DefaultSubjects[locale]; !ok {
					t.Fatalf("no default subject")
				}
				tpl, err := readDefaultEmailTemplate(templateFS, def, locale)
				if err != nil {
					t.Fatalf("built-in template missing: %v", err)
				}
				if !strings.Contains(tpl.HTML, `<html lang="`+string(locale)+`">`) {
					t.Errorf("html does not declare lang=%q", locale)
				}

				payload := make(map[string]string, len(def.Variables))
				for _, variable := range def.Variables {
					payload[variable] = "https://example.test/" + strings.ToLower(variable) + "-value"
				}
				rendered, err := store.Render(ctx, key, locale, payload)
				if err != nil {
					t.Fatalf("Render: %v", err)
				}
				for name, body := range map[string]string{"subject": rendered.Subject, "html": rendered.HTMLBody, "text": rendered.TextBody} {
					if strings.TrimSpace(body) == "" {
						t.Errorf("%s is empty", name)
					}
					if leftoverTemplateAction.MatchString(body) {
						t.Errorf("%s contains an unresolved placeholder: %s", name, body)
					}
				}
				if !strings.Contains(rendered.Subject, payload["AppName"]) {
					t.Errorf("subject does not contain the app name: %q", rendered.Subject)
				}
				// Every variable the template declares appears in both bodies,
				// so a translation cannot silently drop a link or the username.
				for _, variable := range def.Variables {
					if !strings.Contains(rendered.HTMLBody, payload[variable]) {
						t.Errorf("html does not contain %s", variable)
					}
					if !strings.Contains(rendered.TextBody, payload[variable]) {
						t.Errorf("text does not contain %s", variable)
					}
				}
			})
		}
	}
}

// Guards against a language directory that is a copy of another language.
func TestEmailDefaultTemplatesAreTranslated(t *testing.T) {
	for _, key := range EmailTemplateKeys() {
		def := emailTemplateRegistry[key]
		seenText := map[string]EmailLocale{}
		seenSubject := map[string]EmailLocale{}
		for _, locale := range EmailLocales() {
			tpl, err := readDefaultEmailTemplate(templateFS, def, locale)
			if err != nil {
				t.Fatalf("%s/%s: %v", key, locale, err)
			}
			if other, dup := seenText[tpl.Text]; dup {
				t.Errorf("%s: %s text body is identical to %s", key, locale, other)
			}
			seenText[tpl.Text] = locale
			// Some subjects are legitimately identical ("Test SMTP" in fr/it).
			if other, dup := seenSubject[tpl.Subject]; dup && key != EmailTemplateTest {
				t.Errorf("%s: %s subject is identical to %s", key, locale, other)
			}
			seenSubject[tpl.Subject] = locale
		}
	}
}

func TestEmailDefaultTemplateFallsBackToEnglish(t *testing.T) {
	def := EmailTemplateDefinition{
		Key:             EmailTemplateTest,
		BaseName:        "test_email",
		DefaultSubjects: map[EmailLocale]string{"en": "English subject", "fr": "Sujet"},
		Variables:       []string{"AppName"},
	}
	fsys := fstest.MapFS{
		"templates/en/test_email.html": {Data: []byte("<p>english html</p>")},
		"templates/en/test_email.txt":  {Data: []byte("english text")},
		// fr has a subject but no bodies; it has neither in it.
	}
	for _, locale := range []EmailLocale{"fr", "it"} {
		tpl, err := defaultEmailTemplate(fsys, def, locale)
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if tpl.Subject != "English subject" || tpl.Text != "english text" || tpl.Source != "default" {
			t.Fatalf("%s: fallback = %+v, want the English default", locale, tpl)
		}
		if tpl.Locale != locale {
			t.Fatalf("%s: fallback locale = %q, want the requested locale", locale, tpl.Locale)
		}
	}
}

func TestEmailTemplateOverrideAppliesOnlyToItsLocale(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	t.Cleanup(func() { cleanupMailTables(t, db) })
	store := NewEmailTemplateStore(db)
	ctx := context.Background()

	save := func(locale EmailLocale, subject string) {
		t.Helper()
		if err := store.SaveOverride(ctx, EmailTemplatePasswordReset, locale, EmailTemplateOverride{
			Subject: subject,
			HTML:    "<p>{{.ActionURL}}</p>",
			Text:    "{{.ActionURL}}",
			Enabled: true,
		}, ""); err != nil {
			t.Fatalf("SaveOverride %s: %v", locale, err)
		}
	}
	save("de", "Override DE")
	save("en", "Override EN")

	cases := []struct {
		locale      EmailLocale
		wantSource  string
		wantSubject string
	}{
		// (a) override in the recipient's language.
		{"de", "db", "Override DE"},
		{"en", "db", "Override EN"},
		// (b) built-in default in the recipient's language, never another
		// language's override.
		{"fr", "default", emailTemplateRegistry[EmailTemplatePasswordReset].DefaultSubjects["fr"]},
		{"es", "default", emailTemplateRegistry[EmailTemplatePasswordReset].DefaultSubjects["es"]},
	}
	for _, tc := range cases {
		tpl, err := store.GetEffective(ctx, EmailTemplatePasswordReset, tc.locale)
		if err != nil {
			t.Fatalf("GetEffective %s: %v", tc.locale, err)
		}
		if tpl.Source != tc.wantSource || tpl.Subject != tc.wantSubject || tpl.Locale != tc.locale {
			t.Errorf("GetEffective %s = source %q subject %q locale %q, want %q %q %q",
				tc.locale, tpl.Source, tpl.Subject, tpl.Locale, tc.wantSource, tc.wantSubject, tc.locale)
		}
	}

	// An unsupported recipient locale resolves to English and so gets the
	// English override.
	tpl, err := store.GetEffective(ctx, EmailTemplatePasswordReset, EmailLocale("pt"))
	if err != nil {
		t.Fatalf("GetEffective pt: %v", err)
	}
	if tpl.Subject != "Override EN" {
		t.Fatalf("unsupported locale subject = %q, want the English override", tpl.Subject)
	}

	locales, err := store.OverrideLocales(ctx, EmailTemplatePasswordReset)
	if err != nil {
		t.Fatalf("OverrideLocales: %v", err)
	}
	if strings.Join(emailLocaleStrings(locales), ",") != "de,en" {
		t.Fatalf("OverrideLocales = %v, want [de en]", locales)
	}

	// Resetting one language keeps the others.
	if err := store.ResetOverride(ctx, EmailTemplatePasswordReset, "en"); err != nil {
		t.Fatalf("ResetOverride en: %v", err)
	}
	locales, err = store.OverrideLocales(ctx, EmailTemplatePasswordReset)
	if err != nil {
		t.Fatalf("OverrideLocales after reset: %v", err)
	}
	if strings.Join(emailLocaleStrings(locales), ",") != "de" {
		t.Fatalf("OverrideLocales after reset = %v, want [de]", locales)
	}

	if err := store.SaveOverride(ctx, EmailTemplatePasswordReset, "pt", EmailTemplateOverride{
		Subject: "x", HTML: "<p>{{.ActionURL}}</p>", Text: "{{.ActionURL}}", Enabled: true,
	}, ""); err == nil {
		t.Fatal("SaveOverride accepted an unsupported locale")
	}
}

func emailLocaleStrings(locales []EmailLocale) []string {
	out := make([]string, len(locales))
	for i, locale := range locales {
		out[i] = string(locale)
	}
	return out
}

func localeMailSettings() *settings.SettingsStore {
	return settings.NewStoreForTest(map[string]string{
		"app.name":      "Skadia",
		"app.url":       "https://fit.example.test",
		"smtp.host":     "smtp.example.test",
		"smtp.port":     "587",
		"smtp.from":     "noreply@example.test",
		"smtp.username": "",
		"smtp.password": "",
		"smtp.tls":      "starttls",
	})
}

func TestEmailWorkerRendersJobInQueuedLocale(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := context.Background()
	mailer := NewMailerWithDB(db, localeMailSettings(), testOutboxSecrets)

	delivered := map[string]string{}
	mailer.deliverRaw = func(to, subject, templateName, htmlBody, textBody string) error {
		delivered[to] = subject
		return nil
	}

	linkMail, err := mailer.prepareLinkEmail()
	if err != nil {
		t.Fatal(err)
	}
	linkMail.SendResetEmail("", "fr@example.test", ResolveEmailLocale("fr"), "ada", "raw")
	linkMail.SendResetEmail("", "pt@example.test", ResolveEmailLocale("pt"), "ada", "raw")
	linkMail.SendResetEmail("", "empty@example.test", ResolveEmailLocale(""), "ada", "raw")

	if err := NewEmailWorker("worker-locale", mailer, 10).ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce: %v", err)
	}
	subjects := emailTemplateRegistry[EmailTemplatePasswordReset].DefaultSubjects
	want := map[string]string{
		"fr@example.test":    strings.ReplaceAll(subjects["fr"], "{{.AppName}}", "Skadia"),
		"pt@example.test":    strings.ReplaceAll(subjects["en"], "{{.AppName}}", "Skadia"),
		"empty@example.test": strings.ReplaceAll(subjects["en"], "{{.AppName}}", "Skadia"),
	}
	for to, subject := range want {
		if delivered[to] != subject {
			t.Errorf("subject to %s = %q, want %q", to, delivered[to], subject)
		}
	}
}

func TestMailerWithoutOutboxRendersInRequestedLocale(t *testing.T) {
	mailer := NewMailer(localeMailSettings())
	done := make(chan string, 1)
	mailer.deliverRaw = func(to, subject, templateName, htmlBody, textBody string) error {
		done <- subject
		return nil
	}
	linkMail, err := mailer.prepareLinkEmail()
	if err != nil {
		t.Fatal(err)
	}
	linkMail.SendDeletionEmail("", "it@example.test", ResolveEmailLocale("it"), "ada", "raw")
	select {
	case subject := <-done:
		want := strings.ReplaceAll(emailTemplateRegistry[EmailTemplateAccountDeletion].DefaultSubjects["it"], "{{.AppName}}", "Skadia")
		if subject != want {
			t.Fatalf("subject = %q, want %q", subject, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("email was not delivered")
	}
}

// outboxLocale returns the locale of the single queued job for templateKey
// addressed to recipient.
func outboxLocale(t *testing.T, db *database.DB, templateKey EmailTemplateKey, recipient string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows, err := db.Pool.Query(context.Background(),
			`SELECT id, recipient_ciphertext, locale FROM email_outbox WHERE template_key = $1`, string(templateKey))
		if err != nil {
			t.Fatalf("query email_outbox: %v", err)
		}
		var found []string
		for rows.Next() {
			var id, ciphertext, locale string
			if err := rows.Scan(&id, &ciphertext, &locale); err != nil {
				t.Fatalf("scan email_outbox: %v", err)
			}
			plain, err := testOutboxSecrets.Open(secretstore.MailRecipient(id), ciphertext)
			if err != nil {
				t.Fatalf("decrypt recipient: %v", err)
			}
			if plain == recipient {
				found = append(found, locale)
			}
		}
		rows.Close()
		if len(found) > 1 {
			t.Fatalf("%d %s jobs for %s, want 1", len(found), templateKey, recipient)
		}
		if len(found) == 1 {
			return found[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s job queued for %s", templateKey, recipient)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRegisterQueuesVerificationInChosenLocale(t *testing.T) {
	stubHIBP(t)
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"smtp.host": "smtp.invalid",
		"smtp.from": "noreply@example.com",
	})
	suffix := uuid.NewString()
	insertExistingUser(t, db, suffix)

	email := "mail-locale-" + suffix + "@example.com"
	username := "maillocale_" + strings.ReplaceAll(suffix[:8], "-", "_")
	rr := registerWithBody(t, h, `{"email":"`+email+`","username":"`+username+`","password":"correct horse battery staple","locale":"es"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("Register status = %d, body=%s", rr.Code, rr.Body.String())
	}
	if got := outboxLocale(t, db, EmailTemplateVerification, email); got != "es" {
		t.Fatalf("verification email locale = %q, want es", got)
	}
}

func TestAdminApprovalNotificationUsesEachAdminsLocale(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := context.Background()
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"smtp.host": "smtp.invalid",
		"smtp.from": "noreply@example.com",
	})

	suffix := uuid.NewString()[:8]
	admins := map[string]string{
		"admin-fr-" + suffix + "@example.test": "fr",
		"admin-de-" + suffix + "@example.test": "de",
	}
	for email, locale := range admins {
		id := uuid.NewString()
		if _, err := db.Pool.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active, locale)
			 VALUES ($1, $2, $3, true, 'test', true, true, $4)`,
			id, "adm_"+locale+"_"+suffix, email, locale,
		); err != nil {
			t.Fatalf("insert admin: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id) })
	}
	pendingEmail := "pending-" + suffix + "@example.test"
	pending := &model.User{ID: uuid.NewString(), Username: "pending_" + suffix, Email: &pendingEmail, Locale: "it"}
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source, locale)
		 VALUES ($1, $2, $3, false, 'email', 'it')`,
		pending.ID, pending.Username, pendingEmail,
	); err != nil {
		t.Fatalf("insert pending user: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, pending.ID) })

	h.notifyAdminsNewRegistration(pending)

	for email, locale := range admins {
		if got := outboxLocale(t, db, EmailTemplateAdminApprovalNeeded, email); got != locale {
			t.Errorf("approval email to %s locale = %q, want the admin's %q", email, got, locale)
		}
	}
}

func TestAdminInviteIsSentInEnglish(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	h := newDBBackedAuthHandler(t, db, map[string]string{
		"smtp.host": "smtp.invalid",
		"smtp.from": "noreply@example.com",
	})
	suffix := uuid.NewString()
	email := "invite-locale-" + suffix + "@example.com"
	username := "invite_locale_" + strings.ReplaceAll(suffix[:8], "-", "_")

	body := bytes.NewBufferString(`{"email":"` + email + `","username":"` + username + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users", body)
	req.RemoteAddr = net.JoinHostPort("127.0.0.1", "12345")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-000000000001"))
	rr := httptest.NewRecorder()
	h.AdminCreateUser(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("AdminCreateUser invite status = %d, body=%s", rr.Code, rr.Body.String())
	}
	if got := outboxLocale(t, db, EmailTemplateInviteUser, email); got != "en" {
		t.Fatalf("invitation locale = %q, want en", got)
	}
}

// The email_outbox.locale column defaults to German for writers that predate
// it; Enqueue must therefore always write the resolved locale itself.
func TestEmailOutboxEnqueueWritesLocaleExplicitly(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := context.Background()
	payload := map[string]string{"AppName": "Skadia", "AppURL": "https://fit.example.test", "Username": "ada", "ActionURL": "https://fit.example.test/x"}
	for raw, want := range map[EmailLocale]string{"": "en", "pt": "en", "fr": "fr"} {
		id, err := store.Enqueue(ctx, EmailJob{TemplateKey: EmailTemplatePasswordReset, Locale: raw, Recipient: "explicit@example.test", Payload: payload})
		if err != nil {
			t.Fatalf("Enqueue %q: %v", raw, err)
		}
		var got string
		if err := db.Pool.QueryRow(ctx, `SELECT locale FROM email_outbox WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatalf("read locale: %v", err)
		}
		if got != want {
			t.Errorf("Enqueue locale %q stored %q, want %q", raw, got, want)
		}
	}
}

func TestEmailTemplateOverrideLocalesByKey(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	t.Cleanup(func() { cleanupMailTables(t, db) })
	store := NewEmailTemplateStore(db)
	ctx := context.Background()
	for _, locale := range []EmailLocale{"it", "de"} {
		if err := store.SaveOverride(ctx, EmailTemplateVerification, locale, EmailTemplateOverride{
			Subject: "s", HTML: "<p>{{.ActionURL}}</p>", Text: "{{.ActionURL}}", Enabled: true,
		}, ""); err != nil {
			t.Fatalf("SaveOverride %s: %v", locale, err)
		}
	}
	got, err := store.OverrideLocalesByKey(ctx)
	if err != nil {
		t.Fatalf("OverrideLocalesByKey: %v", err)
	}
	if len(got) != len(EmailTemplateKeys()) {
		t.Fatalf("OverrideLocalesByKey has %d keys, want %d", len(got), len(EmailTemplateKeys()))
	}
	if strings.Join(emailLocaleStrings(got[EmailTemplateVerification]), ",") != "de,it" {
		t.Fatalf("verify_email overrides = %v, want [de it]", got[EmailTemplateVerification])
	}
	if pr := got[EmailTemplatePasswordReset]; pr == nil || len(pr) != 0 {
		t.Fatalf("reset_password overrides = %#v, want an empty list", pr)
	}
}
