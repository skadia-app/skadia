package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_UsersLocaleDefaultEnglish(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	insertUser := func(suffix, locale string) string {
		t.Helper()
		id := uuid.NewString()
		name := "mig_locale_" + suffix + "_" + id[:8]
		var err error
		if locale == "" {
			_, err = pool.Exec(ctx,
				`INSERT INTO users (id, username, email, email_verified, registration_source)
				 VALUES ($1, $2, $3, true, 'test')`, id, name, name+"@example.com")
		} else {
			_, err = pool.Exec(ctx,
				`INSERT INTO users (id, username, email, email_verified, registration_source, locale)
				 VALUES ($1, $2, $3, true, 'test', $4)`, id, name, name+"@example.com", locale)
		}
		if err != nil {
			t.Fatalf("insert user: %v", err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id) })
		return id
	}
	localeOf := func(id string) string {
		t.Helper()
		var locale string
		if err := pool.QueryRow(ctx, `SELECT locale FROM users WHERE id = $1`, id).Scan(&locale); err != nil {
			t.Fatalf("read locale: %v", err)
		}
		return locale
	}

	if got := localeOf(insertUser("default", "")); got != "en" {
		t.Fatalf("default locale = %q, want en", got)
	}
	// Accounts that explicitly store German keep it: only the default changed.
	if got := localeOf(insertUser("german", "de")); got != "de" {
		t.Fatalf("explicit locale = %q, want de", got)
	}
}
