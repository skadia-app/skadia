package auth

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

var testOutboxSecrets = secretstoretest.Ring(1)

func testMailDB(t *testing.T) *database.DB {
	t.Helper()
	return &database.DB{Pool: testdb.Open(t)}
}

func cleanupMailTables(t *testing.T, db *database.DB) {
	t.Helper()
	ctx := context.Background()
	_, _ = db.Pool.Exec(ctx, `DELETE FROM email_outbox`)
	_, _ = db.Pool.Exec(ctx, `DELETE FROM email_templates WHERE key = ANY($1)`, []string{
		string(EmailTemplatePasswordReset),
		string(EmailTemplateVerification),
	})
}

func TestEmailTemplateStoreFallsBackToEmbeddedDefault(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailTemplateStore(db)

	template, err := store.GetEffective(context.Background(), EmailTemplatePasswordReset, DefaultEmailLocale)
	if err != nil {
		t.Fatalf("GetEffective: %v", err)
	}
	if template.Source != "default" {
		t.Fatalf("expected default template source, got %q", template.Source)
	}

	rendered, err := store.Render(context.Background(), EmailTemplatePasswordReset, DefaultEmailLocale, map[string]string{
		"AppName":   "Skadia",
		"AppURL":    "https://fit.example.test",
		"Username":  "ada",
		"ActionURL": "https://fit.example.test/reset-password?token=raw",
	})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(rendered.HTMLBody, "https://fit.example.test/reset-password?token=raw") {
		t.Fatalf("rendered HTML body does not contain action URL: %s", rendered.HTMLBody)
	}
	if !strings.Contains(rendered.TextBody, "https://fit.example.test/reset-password?token=raw") {
		t.Fatalf("rendered text body does not contain action URL: %s", rendered.TextBody)
	}
	if rendered.Subject == "" {
		t.Fatal("rendered subject must not be empty")
	}
}

func TestEmailTemplateStoreRejectsUnknownVariables(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailTemplateStore(db)

	err := store.SaveOverride(context.Background(), EmailTemplatePasswordReset, DefaultEmailLocale, EmailTemplateOverride{
		Subject: "{{.Unknown}}",
		HTML:    "<p>{{.Username}}</p>",
		Text:    "{{.Username}}",
		Enabled: true,
	}, "00000000-0000-0000-0000-000000000001")
	if !errors.Is(err, ErrEmailTemplateValidation) {
		t.Fatalf("expected validation error for unknown variable, got %v", err)
	}
}

func TestEmailTemplateStoreRejectsDisablingMandatoryTemplates(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailTemplateStore(db)

	err := store.SaveOverride(context.Background(), EmailTemplatePasswordReset, DefaultEmailLocale, EmailTemplateOverride{
		Subject: "[{{.AppName}}] reset",
		HTML:    "<p>{{.ActionURL}}</p>",
		Text:    "{{.ActionURL}}",
		Enabled: false,
	}, "00000000-0000-0000-0000-000000000001")
	if !errors.Is(err, ErrEmailTemplateValidation) {
		t.Fatalf("expected validation error for disabled mandatory template, got %v", err)
	}
}

// Saving asks for the link the recipient needs, in both bodies. What was stored
// without it is still sent.
func TestEmailTemplateSaveRequiresActionLink(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	t.Cleanup(func() { cleanupMailTables(t, db) })
	store := NewEmailTemplateStore(db)
	ctx := t.Context()
	const htmlLink, textLink = `<a href="{{.ActionURL}}">Open</a>`, "{{ .ActionURL }}"

	for _, tc := range []struct {
		name, html, text string
		accepted         bool
	}{
		{"link in both", htmlLink, textLink, true},
		{"link as HTML text", "<p>{{.ActionURL}}</p>", textLink, true},
		{"not in HTML", "<p>{{.Username}}</p>", textLink, false},
		{"only in an HTML comment", "<p>Hello</p><!-- {{.ActionURL}} -->", textLink, false},
		{"not in text", htmlLink, "{{.Username}}", false},
	} {
		err := store.SaveOverride(ctx, EmailTemplatePasswordReset, "en", EmailTemplateOverride{Subject: "Reset", HTML: tc.html, Text: tc.text, Enabled: true}, "")
		if tc.accepted && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !tc.accepted && (!errors.Is(err, ErrEmailTemplateValidation) || !strings.Contains(err.Error(), "{{.ActionURL}}")) {
			t.Errorf("%s: error = %v, want a refusal that names the link", tc.name, err)
		}
	}

	// The built-in texts pass, and templates that know no such link need none.
	for _, key := range EmailTemplateKeys() {
		for _, locale := range EmailLocales() {
			tpl, err := defaultEmailTemplate(templateFS, emailTemplateRegistry[key], locale)
			if err != nil {
				t.Fatal(err)
			}
			if err := requireActionLink(key, EmailTemplateOverride{Subject: tpl.Subject, HTML: tpl.HTML, Text: tpl.Text}); err != nil {
				t.Errorf("%s/%s: %v", key, locale, err)
			}
		}
	}

	if _, err := db.Pool.Exec(ctx, `UPDATE email_templates SET html_body = '<p>old</p>', text_body = 'old' WHERE key = $1 AND locale = 'en'`, string(EmailTemplatePasswordReset)); err != nil {
		t.Fatal(err)
	}
	payload := map[string]string{"AppName": "Skadia", "AppURL": "https://fit.example.test", "Username": "ada", "ActionURL": "https://fit.example.test/reset-password?token=raw"}
	if rendered, err := store.Render(ctx, EmailTemplatePasswordReset, "en", payload); err != nil || rendered.TextBody != "old" {
		t.Errorf("stored template without the link: %+v, %v", rendered, err)
	}
}

func TestEmailOutboxClaimPreventsDoubleDelivery(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := context.Background()

	jobID, err := store.Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "claim-once@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=raw",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	first, err := store.Claim(ctx, "worker-a", 5, time.Now())
	if err != nil {
		t.Fatalf("first Claim: %v", err)
	}
	if len(first) != 1 || first[0].ID != jobID {
		t.Fatalf("expected worker-a to claim job %s, got %#v", jobID, first)
	}

	second, err := store.Claim(ctx, "worker-b", 5, time.Now())
	if err != nil {
		t.Fatalf("second Claim: %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("expected worker-b to claim no already-running jobs, got %#v", second)
	}

	// Only the worker that holds the claim stores the result.
	if err := store.MarkSent(ctx, jobID, "worker-b"); !errors.Is(err, errEmailJobNotClaimed) {
		t.Errorf("MarkSent of another worker: %v", err)
	}
	if err := store.MarkFailed(ctx, jobID, "worker-b", errors.New("late"), time.Now()); !errors.Is(err, errEmailJobNotClaimed) {
		t.Errorf("MarkFailed of another worker: %v", err)
	}
	if err := store.Release(ctx, "worker-b", first); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSent(ctx, jobID, "worker-a"); err != nil {
		t.Fatalf("MarkSent: %v", err)
	}
	if err := store.MarkFailed(ctx, jobID, "worker-a", errors.New("late"), time.Now()); !errors.Is(err, errEmailJobNotClaimed) {
		t.Errorf("a sent mail went back into the queue: %v", err)
	}
}

func TestEmailOutboxEncryptsQueuedRecipientAndPayload(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := context.Background()

	jobID, err := store.Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "encrypted-recipient@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=secret-token",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var recipientCiphertext, payloadCiphertext string
	if err := db.Pool.QueryRow(ctx,
		`SELECT recipient_ciphertext, payload_ciphertext FROM email_outbox WHERE id = $1`,
		jobID,
	).Scan(&recipientCiphertext, &payloadCiphertext); err != nil {
		t.Fatalf("query encrypted job: %v", err)
	}
	if strings.Contains(recipientCiphertext, "encrypted-recipient@example.test") || strings.Contains(payloadCiphertext, "secret-token") {
		t.Fatalf("outbox stored plaintext recipient/payload: recipient=%q payload=%q", recipientCiphertext, payloadCiphertext)
	}

	claimed, err := store.Claim(ctx, "decrypt-worker", 1, time.Now())
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed jobs=%d, want 1", len(claimed))
	}
	if claimed[0].Recipient != "encrypted-recipient@example.test" || claimed[0].Payload["ActionURL"] == "" {
		t.Fatalf("claimed decrypted job = %#v", claimed[0])
	}
}

func TestAdminApprovalNotificationStoresPendingUserID(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := context.Background()
	pendingUserID := "00000000-0000-0000-0000-000000000011"
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, 'pending-user', 'pending-user@example.test', false, 'email')
		 ON CONFLICT (id) DO NOTHING`,
		pendingUserID,
	); err != nil {
		t.Fatalf("insert pending user: %v", err)
	}

	st := settings.NewStoreForTest(map[string]string{
		"app.name":  "Skadia",
		"app.url":   "https://fit.example.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
		"smtp.tls":  "starttls",
	})
	mailer := NewMailerWithDB(db, st, testOutboxSecrets)

	mailer.SendAdminApprovalNeeded(pendingUserID, "admin@example.test", DefaultEmailLocale, "pending-user", "pending-user@example.test")

	var storedUserID string
	if err := db.Pool.QueryRow(ctx,
		`SELECT user_id::text FROM email_outbox WHERE template_key = $1`,
		string(EmailTemplateAdminApprovalNeeded),
	).Scan(&storedUserID); err != nil {
		t.Fatalf("query admin approval outbox row: %v", err)
	}
	if storedUserID != pendingUserID {
		t.Fatalf("stored user_id=%q, want pending user %q", storedUserID, pendingUserID)
	}
}

func TestEmailOutboxRedactsTerminalJobs(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := context.Background()
	userID := "00000000-0000-0000-0000-000000000001"
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, 'outbox-user', 'outbox@example.test', true, 'test')
		 ON CONFLICT (id) DO NOTHING`,
		userID,
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	jobID, err := store.Enqueue(ctx, EmailJob{
		UserID:      userID,
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "reset@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=secret-token",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := store.Claim(ctx, "worker", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSent(ctx, jobID, "worker"); err != nil {
		t.Fatalf("MarkSent: %v", err)
	}

	var recipient string
	var payload map[string]string
	if err := db.Pool.QueryRow(ctx, `SELECT recipient, payload FROM email_outbox WHERE id = $1`, jobID).Scan(&recipient, &payload); err != nil {
		t.Fatalf("query sent job: %v", err)
	}
	if recipient != "" || len(payload) != 0 {
		t.Fatalf("terminal job retained recipient/payload: recipient=%q payload=%v", recipient, payload)
	}
}

func TestEmailWorkerExpiresStalePendingJob(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := context.Background()

	jobID, err := store.Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "expired@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=expired-token",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET expires_at = now() - interval '1 minute' WHERE id = $1`, jobID); err != nil {
		t.Fatalf("expire job: %v", err)
	}

	st := settings.NewStoreForTest(map[string]string{
		"app.name":  "Skadia",
		"app.url":   "https://fit.example.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
		"smtp.tls":  "starttls",
	})
	mailer := NewMailerWithDB(db, st, testOutboxSecrets)
	mailer.deliverRaw = func(to, subject, templateName, htmlBody, textBody string) error {
		t.Fatalf("expired job must not be delivered")
		return nil
	}

	worker := NewEmailWorker("expiry-worker", mailer, 5)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce: %v", err)
	}

	var status, recipient string
	var payload map[string]string
	if err := db.Pool.QueryRow(ctx, `SELECT status, recipient, payload FROM email_outbox WHERE id = $1`, jobID).Scan(&status, &recipient, &payload); err != nil {
		t.Fatalf("query expired job: %v", err)
	}
	if status != "failed" || recipient != "" || len(payload) != 0 {
		t.Fatalf("expired job status/recipient/payload = %q/%q/%v, want failed/empty/empty", status, recipient, payload)
	}
}

func TestEmailWorkerExpiresStaleRunningJob(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := context.Background()

	jobID, err := store.Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "expired-running@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=expired-running-token",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := store.Claim(ctx, "dead-worker", 1, time.Now()); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if _, err := db.Pool.Exec(ctx,
		`UPDATE email_outbox
		    SET expires_at = now() - interval '1 minute',
		        claimed_at = now() - interval '20 minutes'
		  WHERE id = $1`,
		jobID,
	); err != nil {
		t.Fatalf("age running job: %v", err)
	}

	st := settings.NewStoreForTest(map[string]string{
		"app.name":  "Skadia",
		"app.url":   "https://fit.example.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
		"smtp.tls":  "starttls",
	})
	mailer := NewMailerWithDB(db, st, testOutboxSecrets)
	mailer.deliverRaw = func(to, subject, templateName, htmlBody, textBody string) error {
		t.Fatalf("expired running job must not be delivered")
		return nil
	}

	worker := NewEmailWorker("expiry-worker", mailer, 5)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce: %v", err)
	}

	var status, recipient string
	var payload map[string]string
	if err := db.Pool.QueryRow(ctx, `SELECT status, recipient, payload FROM email_outbox WHERE id = $1`, jobID).Scan(&status, &recipient, &payload); err != nil {
		t.Fatalf("query expired running job: %v", err)
	}
	if status != "failed" || recipient != "" || len(payload) != 0 {
		t.Fatalf("expired running job status/recipient/payload = %q/%q/%v, want failed/empty/empty", status, recipient, payload)
	}
}

func TestEmailWorkerRequeuesStaleRunningJob(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := context.Background()
	store := NewEmailOutboxStore(db, testOutboxSecrets)

	jobID, err := store.Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "stale-claim@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=raw",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	claimed, err := store.Claim(ctx, "dead-worker", 1, time.Now())
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("expected initial claim, got %#v", claimed)
	}
	if _, err := db.Pool.Exec(ctx,
		`UPDATE email_outbox SET claimed_at = $2 WHERE id = $1`,
		jobID, time.Now().Add(-emailRunningJobTimeout-time.Minute),
	); err != nil {
		t.Fatalf("age claimed job: %v", err)
	}

	st := settings.NewStoreForTest(map[string]string{
		"app.name":  "Skadia",
		"app.url":   "https://fit.example.test",
		"smtp.host": "smtp.example.test",
		"smtp.port": "587",
		"smtp.from": "noreply@example.test",
		"smtp.tls":  "starttls",
	})
	mailer := NewMailerWithDB(db, st, testOutboxSecrets)
	var deliveredTo string
	mailer.deliverRaw = func(to, subject, templateName, htmlBody, textBody string) error {
		deliveredTo = to
		return nil
	}

	worker := NewEmailWorker("replacement-worker", mailer, 5)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce: %v", err)
	}
	if deliveredTo != "stale-claim@example.test" {
		t.Fatalf("delivered to %q, want stale-claim@example.test", deliveredTo)
	}

	var status, claimedBy string
	if err := db.Pool.QueryRow(ctx, `SELECT status, claimed_by FROM email_outbox WHERE id = $1`, jobID).Scan(&status, &claimedBy); err != nil {
		t.Fatalf("query job status: %v", err)
	}
	if status != "sent" || claimedBy != "replacement-worker" {
		t.Fatalf("job status/claim = %q/%q, want sent/replacement-worker", status, claimedBy)
	}
}

func TestEmailWorkerSendsClaimedJobAndMarksSent(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := context.Background()

	st := settings.NewStoreForTest(map[string]string{
		"app.name":      "Skadia",
		"app.url":       "https://fit.example.test",
		"smtp.host":     "smtp.example.test",
		"smtp.port":     "587",
		"smtp.from":     "noreply@example.test",
		"smtp.username": "",
		"smtp.password": "",
		"smtp.tls":      "starttls",
	})
	mailer := NewMailerWithDB(db, st, testOutboxSecrets)

	var deliveredTo, deliveredSubject, deliveredHTML string
	mailer.deliverRaw = func(to, subject, templateName, htmlBody, textBody string) error {
		deliveredTo = to
		deliveredSubject = subject
		deliveredHTML = htmlBody
		return nil
	}

	jobID, err := NewEmailOutboxStore(db, testOutboxSecrets).Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "worker-send@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=raw",
		},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	worker := NewEmailWorker("worker-test", mailer, 5)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatalf("ProcessOnce: %v", err)
	}

	if deliveredTo != "worker-send@example.test" {
		t.Fatalf("delivered to %q, want worker-send@example.test", deliveredTo)
	}
	if !strings.Contains(deliveredSubject, "Skadia") {
		t.Fatalf("subject does not contain app name: %q", deliveredSubject)
	}
	if !strings.Contains(deliveredHTML, "https://fit.example.test/reset-password?token=raw") {
		t.Fatalf("html body does not contain action URL: %s", deliveredHTML)
	}

	var status string
	if err := db.Pool.QueryRow(ctx, `SELECT status FROM email_outbox WHERE id = $1`, jobID).Scan(&status); err != nil {
		t.Fatalf("query job status: %v", err)
	}
	if status != "sent" {
		t.Fatalf("job status = %q, want sent", status)
	}
}

// The mails come back in the order in which they became due, also when the
// database joins them in the order of their ids.
func TestEmailOutboxClaimReturnsMailsInDueOrder(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := t.Context()
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	var want []string
	for range 3 {
		id, err := store.Enqueue(ctx, EmailJob{
			TemplateKey: EmailTemplatePasswordReset, Recipient: "a@example.test", Payload: map[string]string{"AppName": "Skadia"},
		})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}
	// The highest id is due first.
	slices.Sort(want)
	slices.Reverse(want)
	for i, id := range want {
		if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET next_attempt_at = now() - make_interval(mins => $2) WHERE id = $1`, id, len(want)-i); err != nil {
			t.Fatal(err)
		}
	}

	// Only a merge join is left, which returns the rows in the order of their ids.
	config := db.Pool.Config()
	config.ConnConfig.RuntimeParams["enable_nestloop"] = "off"
	config.ConnConfig.RuntimeParams["enable_hashjoin"] = "off"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	jobs, err := NewEmailOutboxStore(&database.DB{Pool: pool}, testOutboxSecrets).Claim(ctx, "worker", 5, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(jobs))
	for i, job := range jobs {
		got[i] = job.ID
	}
	if !slices.Equal(got, want) {
		t.Errorf("claimed %v, want the order in which they became due: %v", got, want)
	}
}

// A stop while the first of three mails goes out: its result is stored, and the
// others are free for the next process at once.
func TestEmailWorkerStopStoresResultAndReleasesRest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fails bool
		want  []string // recipients the next process sends to
	}{
		{"the current mail is sent", false, []string{"b@example.test", "c@example.test"}},
		{"the current mail is interrupted", true, []string{"a@example.test", "b@example.test", "c@example.test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testMailDB(t)
			cleanupMailTables(t, db)
			store := NewEmailOutboxStore(db, testOutboxSecrets)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			for i, recipient := range []string{"a@example.test", "b@example.test", "c@example.test"} {
				id, err := store.Enqueue(ctx, EmailJob{
					TemplateKey: EmailTemplatePasswordReset, Recipient: recipient,
					Payload: map[string]string{"AppName": "Skadia", "AppURL": "https://fit.example.test", "Username": "ada", "ActionURL": "https://fit.example.test/reset-password?token=raw"},
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET next_attempt_at = now() - make_interval(mins => $2) WHERE id = $1`, id, 3-i); err != nil {
					t.Fatal(err)
				}
			}

			mailer := NewMailerWithDB(db, localeMailSettings(), testOutboxSecrets)
			var delivered []string
			mailer.deliverRaw = func(to, _, _, _, _ string) error {
				stop()
				if tc.fails {
					return context.Canceled
				}
				delivered = append(delivered, to)
				return nil
			}
			if err := NewEmailWorker("stopping", mailer, 10).ProcessOnce(ctx); err != nil {
				t.Errorf("ProcessOnce: %v", err)
			}
			if want := map[bool]int{false: 1, true: 0}[tc.fails]; len(delivered) != want {
				t.Errorf("the stopping process sent %d mails, want %d", len(delivered), want)
			}
			var counted int
			if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM email_outbox WHERE status = 'pending' AND attempt_count > 0`).Scan(&counted); err != nil || counted != 0 {
				t.Errorf("%d released mails count as tried, %v", counted, err)
			}

			delivered = nil
			mailer.deliverRaw = func(to, _, _, _, _ string) error {
				delivered = append(delivered, to)
				return nil
			}
			if err := NewEmailWorker("next", mailer, 10).ProcessOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			slices.Sort(delivered)
			if !slices.Equal(delivered, tc.want) {
				t.Errorf("the next process sent to %q, want %q", delivered, tc.want)
			}
		})
	}
}

// When another process took over a mail, the worker does not send the rest, which
// it claimed at the same time.
func TestEmailWorkerStopsBatchAfterLostClaim(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	store := NewEmailOutboxStore(db, testOutboxSecrets)
	ctx := t.Context()
	for range 3 {
		if _, err := store.Enqueue(ctx, EmailJob{
			TemplateKey: EmailTemplatePasswordReset, Recipient: "a@example.test",
			Payload: map[string]string{"AppName": "Skadia", "AppURL": "https://fit.example.test", "Username": "ada", "ActionURL": "https://fit.example.test/reset-password?token=raw"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	mailer := NewMailerWithDB(db, localeMailSettings(), testOutboxSecrets)
	sent := 0
	mailer.deliverRaw = func(_, _, _, _, _ string) error {
		sent++
		_, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET claimed_by = 'other', claimed_at = now()`)
		return err
	}
	if err := NewEmailWorker("slow", mailer, 10).ProcessOnce(ctx); err != nil {
		t.Errorf("ProcessOnce: %v", err)
	}
	var other int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE status = 'running' AND claimed_by = 'other'`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if sent != 1 || other != 3 {
		t.Errorf("%d mails sent, %d jobs with the other process, want 1 and 3", sent, other)
	}
}

func TestEmailWorkerRetriesUntilExpiryInsteadOfMaxAttempts(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := context.Background()
	store := NewEmailOutboxStore(db, testOutboxSecrets)

	jobID, err := store.Enqueue(ctx, EmailJob{
		TemplateKey: EmailTemplatePasswordReset,
		Recipient:   "retry-until-expiry@example.test",
		Payload: map[string]string{
			"AppName":   "Skadia",
			"AppURL":    "https://fit.example.test",
			"Username":  "ada",
			"ActionURL": "https://fit.example.test/reset-password?token=still-valid",
		},
		ExpiresAt: time.Now().Add(23 * time.Hour),
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET attempt_count = max_attempts WHERE id = $1`, jobID); err != nil {
		t.Fatalf("prime attempts: %v", err)
	}
	if _, err := store.Claim(ctx, "worker", 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFailed(ctx, jobID, "worker", errors.New("temporary smtp outage"), time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}

	var status, recipientCiphertext, payloadCiphertext string
	var payload map[string]string
	if err := db.Pool.QueryRow(ctx, `SELECT status, recipient_ciphertext, payload_ciphertext, payload FROM email_outbox WHERE id = $1`, jobID).Scan(&status, &recipientCiphertext, &payloadCiphertext, &payload); err != nil {
		t.Fatalf("query retry job: %v", err)
	}
	if status != "pending" || recipientCiphertext == "" || payloadCiphertext == "" || len(payload) != 0 {
		t.Fatalf("retryable job status/recipient_ciphertext/payload_ciphertext/payload = %q/%q/%q/%v, want pending/retained ciphertext/redacted plaintext", status, recipientCiphertext, payloadCiphertext, payload)
	}
}

// Without a key to encrypt it, a mail is not queued but sent directly. Those
// already in the queue go out as long as their key is among the previous ones.
func TestMailerWithoutKeyToEncrypt(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	keys := secretstore.Keys{Current: strings.Repeat("0a", 32)}
	full, err := secretstore.NewRing(keys)
	if err != nil {
		t.Fatal(err)
	}
	readOnly, err := secretstore.NewRing(secretstore.Keys{Previous: []string{keys.Current}})
	if err != nil {
		t.Fatal(err)
	}
	st := settings.NewStoreForTest(map[string]string{
		"app.name": "Skadia", "app.url": "https://fit.example.test", "smtp.host": "smtp.example.test", "smtp.port": "587", "smtp.from": "noreply@example.test", "smtp.tls": "starttls",
	})
	delivered := make(chan string, 2)
	send := func(secrets *secretstore.Ring, to string) *Mailer {
		mailer := NewMailerWithDB(db, st, secrets)
		mailer.deliverRaw = func(to, _, _, _, _ string) error {
			delivered <- to
			return nil
		}
		mailer.SendAdminApprovalNeeded("", to, DefaultEmailLocale, "ada", "ada@example.test")
		return mailer
	}
	expect := func(name, to string, queued int) {
		t.Helper()
		select {
		case got := <-delivered:
			if got != to {
				t.Errorf("%s: delivered to %q", name, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: not delivered", name)
		}
		var pending int
		if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM email_outbox WHERE status = 'pending'`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending != queued {
			t.Errorf("%s: %d mails in the queue, want %d", name, pending, queued)
		}
	}
	send(full, "queued@example.test")
	if send(nil, "direct@example.test").HasOutbox() {
		t.Error("there is a queue without a key")
	}
	expect("no key", "direct@example.test", 1)
	mailer := send(readOnly, "previous@example.test")
	expect("only a previous key", "previous@example.test", 1)
	if err := NewEmailWorker("worker", mailer, 5).ProcessOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect("the queued mail", "queued@example.test", 0)
}

// A mail that was queued with another key waits for a server that has it and
// does not hold up the others.
func TestEmailWorkerSkipsUnreadableJob(t *testing.T) {
	db := testMailDB(t)
	cleanupMailTables(t, db)
	ctx := t.Context()
	enqueue := func(secrets *secretstore.Ring, recipient string) string {
		id, err := NewEmailOutboxStore(db, secrets).Enqueue(ctx, EmailJob{
			TemplateKey: EmailTemplatePasswordReset, Recipient: recipient,
			Payload: map[string]string{"AppName": "Skadia", "AppURL": "https://fit.example.test", "Username": "ada", "ActionURL": "https://fit.example.test/reset-password?token=raw"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	otherSecrets := secretstoretest.Ring(2)
	foreign := enqueue(otherSecrets, "other-key@example.test")
	moved, readable := enqueue(testOutboxSecrets, "moved@example.test"), enqueue(testOutboxSecrets, "readable@example.test")
	// The recipient of another mail cannot be put in its place.
	if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET recipient_ciphertext = (SELECT recipient_ciphertext FROM email_outbox WHERE id = $2) WHERE id = $1`, moved, readable); err != nil {
		t.Fatal(err)
	}

	st := settings.NewStoreForTest(map[string]string{
		"app.name": "Skadia", "app.url": "https://fit.example.test", "smtp.host": "smtp.example.test", "smtp.port": "587", "smtp.from": "noreply@example.test", "smtp.tls": "starttls",
	})
	process := func(secrets *secretstore.Ring) []string {
		var delivered []string
		mailer := NewMailerWithDB(db, st, secrets)
		mailer.deliverRaw = func(to, _, _, _, _ string) error {
			delivered = append(delivered, to)
			return nil
		}
		if err := NewEmailWorker("worker", mailer, 5).ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
		return delivered
	}
	if got := process(testOutboxSecrets); !slices.Equal(got, []string{"readable@example.test"}) {
		t.Fatalf("delivered to %q", got)
	}
	for id, want := range map[string]string{foreign: "pending", moved: "pending", readable: "sent"} {
		var status string
		var stored bool
		if err := db.Pool.QueryRow(ctx, `SELECT status, recipient_ciphertext <> '' FROM email_outbox WHERE id = $1`, id).Scan(&status, &stored); err != nil {
			t.Fatal(err)
		}
		if status != want || stored != (want == "pending") {
			t.Errorf("status %q and recipient kept %t, want %s", status, stored, want)
		}
	}
	// However often a job could not be read, its wait stays the same, and it
	// lines up behind the mails that came in meanwhile.
	if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET attempt_count = 9, next_attempt_at = now() - interval '1 minute' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	process(testOutboxSecrets)
	var waiting int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE status = 'pending' AND next_attempt_at BETWEEN now() + interval '4 minutes' AND now() + interval '5 minutes'`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if waiting != 2 {
		t.Errorf("%d unreadable jobs wait five minutes, want 2", waiting)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET next_attempt_at = now() - interval '1 minute' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	later := enqueue(testOutboxSecrets, "later@example.test")
	if _, err := db.Pool.Exec(ctx, `UPDATE email_outbox SET next_attempt_at = now() - interval '2 minutes' WHERE id = $1`, later); err != nil {
		t.Fatal(err)
	}
	if jobs, err := NewEmailOutboxStore(db, testOutboxSecrets).Claim(ctx, "worker", 1, time.Now()); err != nil || len(jobs) != 1 || jobs[0].ID != later {
		t.Errorf("claimed %v, %v, want the job that is due first", jobs, err)
	}
	if got := process(otherSecrets); !slices.Equal(got, []string{"other-key@example.test"}) {
		t.Errorf("with the other key delivered to %q", got)
	}
}
