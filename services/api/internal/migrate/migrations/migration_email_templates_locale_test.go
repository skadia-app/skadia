package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func readEmailTemplatesLocaleMigration(t *testing.T) (up, down string) {
	t.Helper()
	read := func(suffix string) string {
		matches, err := filepath.Glob("*_email_templates_locale." + suffix + ".sql")
		if err != nil || len(matches) != 1 {
			t.Fatalf("expected 1 *_email_templates_locale.%s.sql file, got %v (err %v)", suffix, matches, err)
		}
		b, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatalf("read %s: %v", matches[0], err)
		}
		return string(b)
	}
	return read("up"), read("down")
}

func emailTemplateLocales(t *testing.T, ctx context.Context, tx pgx.Tx, key string) map[string]string {
	t.Helper()
	rows, err := tx.Query(ctx, `SELECT locale, subject FROM email_templates WHERE key = $1`, key)
	if err != nil {
		t.Fatalf("query email_templates: %v", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var locale, subject string
		if err := rows.Scan(&locale, &subject); err != nil {
			t.Fatalf("scan email_templates: %v", err)
		}
		out[locale] = subject
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate email_templates: %v", err)
	}
	return out
}

func TestMigration_EmailTemplatesLocale_Schema(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const key = "mig_email_locale_schema"
	insert := func(locale string) error {
		_, err := tx.Exec(ctx, `SAVEPOINT s`)
		if err != nil {
			t.Fatalf("savepoint: %v", err)
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO email_templates (key, locale, subject, html_body, text_body) VALUES ($1, $2, 's', 'h', 't')`,
			key, locale)
		if err != nil {
			_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT s`)
		} else {
			_, _ = tx.Exec(ctx, `RELEASE SAVEPOINT s`)
		}
		return err
	}
	for _, locale := range []string{"de", "en", "fr", "it", "es"} {
		if err := insert(locale); err != nil {
			t.Fatalf("insert %s override: %v", locale, err)
		}
	}
	if err := insert("de"); err == nil {
		t.Fatal("duplicate (key, locale) override was accepted")
	}
	if err := insert("pt"); err == nil {
		t.Fatal("unsupported locale override was accepted")
	}

	var outboxDefault string
	if err := tx.QueryRow(ctx,
		`SELECT column_default FROM information_schema.columns
		  WHERE table_name = 'email_outbox' AND column_name = 'locale'`,
	).Scan(&outboxDefault); err != nil {
		t.Fatalf("read email_outbox.locale default: %v", err)
	}
	// Writers that predate the column rendered German, so their rows default
	// to German; current code always writes the locale explicitly.
	if outboxDefault != "'de'::text" {
		t.Fatalf("email_outbox.locale default = %q, want 'de'::text", outboxDefault)
	}
}

// The locale CHECK constraints must list exactly the languages users can pick.
func TestMigration_EmailTemplatesLocale_CheckMatchesSupportedLocales(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	quoted := regexp.MustCompile(`'([^']*)'`)
	want := append([]string(nil), model.SupportedUserLocales...)
	sort.Strings(want)
	for _, constraint := range []string{"email_templates_locale_supported_chk", "email_outbox_locale_supported_chk"} {
		var def string
		if err := pool.QueryRow(ctx,
			`SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1`, constraint,
		).Scan(&def); err != nil {
			t.Fatalf("read %s: %v", constraint, err)
		}
		var got []string
		for _, m := range quoted.FindAllStringSubmatch(def, -1) {
			got = append(got, m[1])
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s allows %v, want model.SupportedUserLocales %v (%s)", constraint, got, want, def)
		}
	}
}

func TestMigration_EmailTemplatesLocale_RoundTrip(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	up, down := readEmailTemplatesLocaleMigration(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const key = "mig_email_locale_roundtrip"
	for _, locale := range []string{"de", "en", "fr"} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO email_templates (key, locale, subject, html_body, text_body) VALUES ($1, $2, $3, 'h', 't')`,
			key, locale, "subject-"+locale); err != nil {
			t.Fatalf("insert %s override: %v", locale, err)
		}
	}
	var queuedID string
	if err := tx.QueryRow(ctx,
		`INSERT INTO email_outbox (template_key, recipient_ciphertext, payload_ciphertext, locale)
		 VALUES ('verify_email', 'c', 'c', 'fr') RETURNING id`,
	).Scan(&queuedID); err != nil {
		t.Fatalf("insert outbox job: %v", err)
	}

	// Down keeps only the German override, which maps to the pre-localization
	// single override, and drops the language columns.
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("exec down.sql: %v", err)
	}
	got := emailTemplateLocalesAfterDown(t, ctx, tx, key)
	if len(got) != 1 || got[0] != "subject-de" {
		t.Fatalf("after down overrides = %v, want only the German one", got)
	}
	var hasLocale bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM information_schema.columns
		                 WHERE table_name IN ('email_templates', 'email_outbox') AND column_name = 'locale')`,
	).Scan(&hasLocale); err != nil {
		t.Fatalf("check locale columns: %v", err)
	}
	if hasLocale {
		t.Fatal("locale column still present after down")
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT dup`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO email_templates (key, subject, html_body, text_body) VALUES ($1, 'dup', 'h', 't')`, key,
	); err == nil {
		t.Fatal("after down a second override for the same key was accepted")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT dup`); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}

	// Up turns the remaining single override into a German one and keeps queued
	// jobs German.
	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("exec up.sql: %v", err)
	}
	if got := emailTemplateLocales(t, ctx, tx, key); len(got) != 1 || got["de"] != "subject-de" {
		t.Fatalf("after up overrides = %v, want {de: subject-de}", got)
	}
	var queuedLocale string
	if err := tx.QueryRow(ctx, `SELECT locale FROM email_outbox WHERE id = $1`, queuedID).Scan(&queuedLocale); err != nil {
		t.Fatalf("read queued job locale: %v", err)
	}
	if queuedLocale != "de" {
		t.Fatalf("queued job locale after up = %q, want de", queuedLocale)
	}
}

func emailTemplateLocalesAfterDown(t *testing.T, ctx context.Context, tx pgx.Tx, key string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `SELECT subject FROM email_templates WHERE key = $1`, key)
	if err != nil {
		t.Fatalf("query email_templates: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			t.Fatalf("scan email_templates: %v", err)
		}
		out = append(out, subject)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate email_templates: %v", err)
	}
	return out
}
