package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func emailTemplateTestRequest(method, path, key, body string, adminID string) (*http.Request, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("key", key)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, adminID))
	return req, httptest.NewRecorder()
}

func TestAdminEmailTemplateOverridePreviewReset(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	adminID := uuid.NewString()
	_, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		 VALUES ($1, $2, $3, true, 'test', true)
		 ON CONFLICT (id) DO NOTHING`,
		adminID, "admin-"+adminID, "admin-"+adminID+"@example.test",
	)
	if err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	_, _ = pool.Exec(ctx, `DELETE FROM email_templates WHERE key = $1`, string(auth.EmailTemplatePasswordReset))

	st := settings.NewStoreForTest(map[string]string{
		"app.name":      "Skadia",
		"app.url":       "https://fit.example.test",
		"smtp.host":     "smtp.example.test",
		"smtp.port":     "587",
		"smtp.from":     "noreply@example.test",
		"smtp.tls":      "starttls",
		"smtp.username": "",
		"smtp.password": "",
	})
	h := &Handler{DB: db, Settings: st, Mailer: auth.NewMailerWithDB(db, st, nil)}

	req, rr := emailTemplateTestRequest(http.MethodPut, "/api/v1/admin/email/templates/reset_password", "reset_password",
		`{"subject":"Reset {{.Username}}","html":"<p>{{.ActionURL}}</p>","text":"{{.ActionURL}}","enabled":true}`,
		adminID)
	h.AdminPutEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("put status=%d body=%s", rr.Code, rr.Body.String())
	}
	assertAuthAuditEvent(t, pool, adminID, "admin_email_template_update", "reset_password")

	req, rr = emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/reset_password/preview", "reset_password",
		`{"payload":{"AppName":"Skadia","AppURL":"https://fit.example.test","Username":"ada","ActionURL":"https://fit.example.test/reset-password?token=raw"}}`,
		adminID)
	h.AdminPreviewEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", rr.Code, rr.Body.String())
	}
	var preview map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if preview["subject"] != "Reset ada" {
		t.Fatalf("preview subject=%q, want Reset ada", preview["subject"])
	}

	req, rr = emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/reset_password/preview", "reset_password",
		`{"subject":"Draft {{.Username}}","html":"<p>Draft {{.ActionURL}}</p>","text":"Draft {{.ActionURL}}","enabled":true,"payload":{"AppName":"Skadia","AppURL":"https://fit.example.test","Username":"ada","ActionURL":"https://fit.example.test/reset-password?token=raw"}}`,
		adminID)
	h.AdminPreviewEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("draft preview status=%d body=%s", rr.Code, rr.Body.String())
	}
	preview = map[string]string{}
	if err := json.Unmarshal(rr.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode draft preview: %v", err)
	}
	if preview["subject"] != "Draft ada" {
		t.Fatalf("draft preview subject=%q, want Draft ada", preview["subject"])
	}

	req, rr = emailTemplateTestRequest(http.MethodDelete, "/api/v1/admin/email/templates/reset_password", "reset_password", "", adminID)
	h.AdminResetEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("reset status=%d body=%s", rr.Code, rr.Body.String())
	}
	assertAuthAuditEvent(t, pool, adminID, "admin_email_template_reset", "reset_password")

	req, rr = emailTemplateTestRequest(http.MethodGet, "/api/v1/admin/email/templates/reset_password", "reset_password", "", adminID)
	h.AdminGetEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if got.Source != "default" {
		t.Fatalf("source=%q, want default", got.Source)
	}
}

func TestAdminEmailTemplateRejectsOversizedDraft(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	adminID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		 VALUES ($1, $2, $3, true, 'test', true)
		 ON CONFLICT (id) DO NOTHING`,
		adminID, "admin-"+adminID, "admin-"+adminID+"@example.test",
	); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	st := settings.NewStoreForTest(map[string]string{"app.name": "Skadia", "app.url": "https://fit.example.test"})
	h := &Handler{DB: db, Settings: st, Mailer: auth.NewMailerWithDB(db, st, nil)}

	oversized := strings.Repeat("x", maxEmailTemplateBodyBytes+1)
	req, rr := emailTemplateTestRequest(http.MethodPut, "/api/v1/admin/email/templates/reset_password", "reset_password",
		`{"subject":"Reset","html":"`+oversized+`","text":"Reset","enabled":true}`,
		adminID)
	h.AdminPutEmailTemplate(rr, req)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("put oversized status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestAdminTemplateTestEmailUsesSharedCooldown(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	adminID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		 VALUES ($1, $2, $3, true, 'test', true)
		 ON CONFLICT (id) DO NOTHING`,
		adminID, "admin-"+adminID, "admin-"+adminID+"@example.test",
	); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	st := settings.NewStoreForTest(map[string]string{
		"app.name":  "Skadia",
		"app.url":   "https://fit.example.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
		"smtp.tls":  "starttls",
	})
	mailer := auth.NewMailerWithDB(db, st, nil)
	mailer.SetDeliverRawForTest(func(to, subject, templateName, htmlBody, textBody string) error { return nil })
	h := &Handler{DB: db, Settings: st, Mailer: mailer}

	req, rr := emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/test_email/test", "test_email", "", adminID)
	h.AdminTestEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("first test status=%d body=%s", rr.Code, rr.Body.String())
	}
	assertAuthAuditEvent(t, pool, adminID, "admin_email_template_test", "test_email")

	req, rr = emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/test_email/test", "test_email", "", adminID)
	h.AdminTestEmailTemplate(rr, req)
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("second test status=%d body=%s", rr.Code, rr.Body.String())
	}
}

// The routes work for the instance, and the address of the administrator is
// read as the account it belongs to.
func TestAdminTestMailsReachTheAdministrator(t *testing.T) {
	fixture := testdb.Open(t)
	pool, accounts := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}, Settings: localizedEmailTemplateSettings()}
	h.Mailer = auth.NewMailerWithDB(h.DB, h.Settings, nil)
	sent := ""
	h.Mailer.SetDeliverRawForTest(func(to, _, _, _, _ string) error { sent = to; return nil })
	for name, run := range map[string]http.HandlerFunc{"settings": h.AdminTestEmail, "template": h.AdminTestEmailTemplate} {
		adminID, want := insertEmailTemplateAdmin(t, fixture, "en"), ""
		if err := fixture.QueryRow(t.Context(), `SELECT email FROM users WHERE id=$1`, adminID).Scan(&want); err != nil {
			t.Fatal(err)
		}
		req, rr := emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/test_email/test", "test_email", "", adminID)
		run(rr, req.WithContext(dbaccount.System(req.Context(), dbaccount.Admin)))
		if rr.Code != http.StatusOK || sent != want {
			t.Errorf("%s: status %d %s, sent to %q, want %q", name, rr.Code, rr.Body, sent, want)
		}
	}
}

func assertAuthAuditEvent(t *testing.T, pool *pgxpool.Pool, adminID, eventType, templateKey string) {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*)
		   FROM auth_audit_log
		  WHERE user_id = $1
		    AND event_type = $2
		    AND details->>'template_key' = $3`,
		adminID, eventType, templateKey,
	).Scan(&count); err != nil {
		t.Fatalf("query auth audit log: %v", err)
	}
	if count != 1 {
		t.Fatalf("auth audit event %s/%s count=%d, want 1", eventType, templateKey, count)
	}
}

func insertEmailTemplateAdmin(t *testing.T, pool *pgxpool.Pool, locale string) string {
	t.Helper()
	adminID := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, locale)
		 VALUES ($1, $2, $3, true, 'test', true, $4)`,
		adminID, "admin-"+adminID, "admin-"+adminID+"@example.test", locale,
	); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, adminID) })
	return adminID
}

func localizedEmailTemplateSettings() *settings.SettingsStore {
	return settings.NewStoreForTest(map[string]string{
		"app.name":  "Skadia",
		"app.url":   "https://fit.example.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
		"smtp.tls":  "starttls",
	})
}

func TestAdminEmailTemplatesPerLocale(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	adminID := insertEmailTemplateAdmin(t, pool, "en")
	const key = "change_email"
	cleanup := func() { _, _ = pool.Exec(context.Background(), `DELETE FROM email_templates WHERE key = $1`, key) }
	cleanup()
	t.Cleanup(cleanup)
	st := localizedEmailTemplateSettings()
	h := &Handler{DB: db, Settings: st, Mailer: auth.NewMailerWithDB(db, st, nil)}
	base := "/api/v1/admin/email/templates/" + key

	req, rr := emailTemplateTestRequest(http.MethodPut, base+"?locale=fr", key,
		`{"subject":"FR {{.Username}}","html":"<p>{{.ActionURL}}</p>","text":"{{.ActionURL}}","enabled":true}`, adminID)
	h.AdminPutEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("put fr status=%d body=%s", rr.Code, rr.Body.String())
	}

	get := func(query string) auth.EmailTemplate {
		t.Helper()
		req, rr := emailTemplateTestRequest(http.MethodGet, base+query, key, "", adminID)
		h.AdminGetEmailTemplate(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("get %s status=%d body=%s", query, rr.Code, rr.Body.String())
		}
		var tpl auth.EmailTemplate
		if err := json.Unmarshal(rr.Body.Bytes(), &tpl); err != nil {
			t.Fatalf("decode get: %v", err)
		}
		return tpl
	}
	if tpl := get("?locale=fr"); tpl.Source != "db" || tpl.Subject != "FR {{.Username}}" || tpl.Locale != "fr" {
		t.Fatalf("fr template = %+v, want the French override", tpl)
	}
	// Other languages keep their built-in default.
	if tpl := get("?locale=it"); tpl.Source != "default" || tpl.Locale != "it" {
		t.Fatalf("it template = %+v, want the Italian default", tpl)
	}
	// Without ?locale= the endpoint addresses German, the language of overrides
	// that predate localization.
	legacy := get("")
	if legacy.Source != "default" || legacy.Locale != "de" {
		t.Fatalf("legacy template = %+v, want the German default", legacy)
	}
	if len(legacy.OverrideLocales) != 1 || legacy.OverrideLocales[0] != "fr" {
		t.Fatalf("override_locales = %v, want [fr]", legacy.OverrideLocales)
	}

	req, rr = emailTemplateTestRequest(http.MethodGet, "/api/v1/admin/email/templates?locale=es", "", "", adminID)
	h.AdminListEmailTemplates(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", rr.Code, rr.Body.String())
	}
	var list struct {
		Templates []auth.EmailTemplate `json:"templates"`
		Locales   []string             `json:"locales"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if strings.Join(list.Locales, ",") != "de,en,fr,it,es" {
		t.Fatalf("list locales = %v", list.Locales)
	}
	var found bool
	for _, tpl := range list.Templates {
		if tpl.Locale != "es" {
			t.Fatalf("list item %s locale = %q, want es", tpl.Key, tpl.Locale)
		}
		if tpl.OverrideLocales == nil {
			t.Fatalf("list item %s has no override_locales", tpl.Key)
		}
		if tpl.Key == key {
			found = true
			if tpl.Source != "default" || len(tpl.OverrideLocales) != 1 || tpl.OverrideLocales[0] != "fr" {
				t.Fatalf("list item %s = %+v, want the Spanish default with a French override", key, tpl)
			}
		}
	}
	if !found {
		t.Fatalf("list does not contain %s", key)
	}

	req, rr = emailTemplateTestRequest(http.MethodPost, base+"/preview?locale=fr", key,
		`{"payload":{"AppName":"Skadia","AppURL":"https://fit.example.test","Username":"ada","ActionURL":"https://fit.example.test/x"}}`, adminID)
	h.AdminPreviewEmailTemplate(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"subject":"FR ada"`) {
		t.Fatalf("preview fr status=%d body=%s", rr.Code, rr.Body.String())
	}

	for _, invalid := range []string{"pt", "xx"} {
		req, rr = emailTemplateTestRequest(http.MethodGet, base+"?locale="+invalid, key, "", adminID)
		h.AdminGetEmailTemplate(rr, req)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "unsupported_locale") {
			t.Fatalf("get ?locale=%s status=%d body=%s, want 400 unsupported_locale", invalid, rr.Code, rr.Body.String())
		}
	}

	// Resetting German leaves the French override in place.
	req, rr = emailTemplateTestRequest(http.MethodDelete, base+"?locale=de", key, "", adminID)
	h.AdminResetEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("reset de status=%d body=%s", rr.Code, rr.Body.String())
	}
	if tpl := get("?locale=fr"); tpl.Source != "db" {
		t.Fatalf("fr override was removed by resetting de")
	}
	req, rr = emailTemplateTestRequest(http.MethodDelete, base+"?locale=fr", key, "", adminID)
	h.AdminResetEmailTemplate(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("reset fr status=%d body=%s", rr.Code, rr.Body.String())
	}
	if tpl := get("?locale=fr"); tpl.Source != "default" || len(tpl.OverrideLocales) != 0 {
		t.Fatalf("after reset fr template = %+v, want default without overrides", tpl)
	}
	var auditLocale string
	if err := pool.QueryRow(ctx,
		`SELECT details->>'locale' FROM auth_audit_log
		  WHERE user_id = $1 AND event_type = 'admin_email_template_update'`, adminID,
	).Scan(&auditLocale); err != nil {
		t.Fatalf("read audit locale: %v", err)
	}
	if auditLocale != "fr" {
		t.Fatalf("audit locale = %q, want fr", auditLocale)
	}
}

func TestAdminTemplateTestEmailLocale(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	st := localizedEmailTemplateSettings()
	mailer := auth.NewMailerWithDB(db, st, nil)
	var subject string
	mailer.SetDeliverRawForTest(func(to, s, templateName, htmlBody, textBody string) error {
		subject = s
		return nil
	})
	h := &Handler{DB: db, Settings: st, Mailer: mailer}
	const key = "verify_email"
	_, _ = pool.Exec(context.Background(), `DELETE FROM email_templates WHERE key = $1`, key)

	cases := []struct {
		adminLocale string
		query       string
		want        string
	}{
		// Without ?locale= the admin's own language is used.
		{"it", "", "[Skadia] Verifica il tuo indirizzo e-mail"},
		// An explicit language wins over the admin's language.
		{"it", "?locale=es", "[Skadia] Verifica tu dirección de correo electrónico"},
	}
	for _, tc := range cases {
		adminID := insertEmailTemplateAdmin(t, pool, tc.adminLocale)
		subject = ""
		req, rr := emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/"+key+"/test"+tc.query, key, "", adminID)
		h.AdminTestEmailTemplate(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("test %q status=%d body=%s", tc.query, rr.Code, rr.Body.String())
		}
		if subject != tc.want {
			t.Fatalf("test %q subject = %q, want %q", tc.query, subject, tc.want)
		}
	}

	adminID := insertEmailTemplateAdmin(t, pool, "de")
	req, rr := emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/email/templates/"+key+"/test?locale=pt", key, "", adminID)
	h.AdminTestEmailTemplate(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("test ?locale=pt status=%d body=%s, want 400", rr.Code, rr.Body.String())
	}
}

func TestAdminSMTPTestEmailUsesAdminLocale(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	st := localizedEmailTemplateSettings()
	mailer := auth.NewMailerWithDB(db, st, nil)
	var subject string
	mailer.SetDeliverRawForTest(func(to, s, templateName, htmlBody, textBody string) error {
		subject = s
		return nil
	})
	h := &Handler{DB: db, Settings: st, Mailer: mailer}
	_, _ = pool.Exec(context.Background(), `DELETE FROM email_templates WHERE key = 'test_email'`)
	adminID := insertEmailTemplateAdmin(t, pool, "es")

	req, rr := emailTemplateTestRequest(http.MethodPost, "/api/v1/admin/settings/test-email", "", "", adminID)
	h.AdminTestEmail(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("test email status=%d body=%s", rr.Code, rr.Body.String())
	}
	if subject != "[Skadia] Prueba de SMTP" {
		t.Fatalf("subject = %q, want the Spanish test subject", subject)
	}
}
