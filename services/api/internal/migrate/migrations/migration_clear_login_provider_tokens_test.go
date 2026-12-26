package migrations_test

import "testing"

func TestMigration_ClearLoginProviderTokens_KeepsTheLink(t *testing.T) {
	for _, topic := range []string{"clear_login_provider_tokens", "clear_late_login_provider_tokens"} {
		t.Run(topic, func(t *testing.T) { testClearsLoginProviderTokens(t, topic) })
	}
}

func testClearsLoginProviderTokens(t *testing.T, topic string) {
	up, _ := migrationSQLFilesByTopic(t, topic)
	_, restoreColumns := migrationSQLFilesByTopic(t, "drop_login_provider_tokens")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, restoreColumns)
	userID := recordingsViewUser(t, tx)
	recordingsViewExec(t, tx, `
		INSERT INTO oauth_connections (user_id, provider, provider_id, provider_email, access_token, refresh_token, token_expiry)
		VALUES ($1, 'test_provider', $1::uuid::text, 'login@example.com', 'access', 'refresh', now())`, userID)

	// Running it again must not change anything either.
	for range 2 {
		recordingsViewExec(t, tx, up)
	}

	var cleared, linked bool
	if err := tx.QueryRow(t.Context(), `
		SELECT access_token IS NULL AND refresh_token IS NULL AND token_expiry IS NULL,
		       provider_id = $1::text AND provider_email = 'login@example.com'
		FROM oauth_connections WHERE user_id = $1::uuid`, userID).Scan(&cleared, &linked); err != nil {
		t.Fatal(err)
	}
	if !cleared || !linked {
		t.Errorf("tokens cleared = %v, login link kept = %v, want both", cleared, linked)
	}
}

func TestMigration_DropLoginProviderTokens_KeepsTheLink(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "drop_login_provider_tokens")
	tx := recordingsViewTx(t)
	userID := recordingsViewUser(t, tx)
	recordingsViewExec(t, tx, `
		INSERT INTO oauth_connections (user_id, provider, provider_id, provider_email, scopes)
		VALUES ($1, 'test_provider', $1::uuid::text, 'login@example.com', 'profile')`, userID)
	recordingsViewExec(t, tx, down)
	recordingsViewExec(t, tx, up)

	for _, column := range []string{"access_token", "refresh_token", "token_expiry"} {
		if columnExists(t, tx, "oauth_connections", column) {
			t.Errorf("oauth_connections.%s still exists", column)
		}
	}
	var linked bool
	if err := tx.QueryRow(t.Context(), `
		SELECT provider = 'test_provider' AND provider_id = $1::text
		       AND provider_email = 'login@example.com' AND scopes = 'profile'
		FROM oauth_connections WHERE user_id = $1::uuid`, userID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if !linked {
		t.Error("login link changed")
	}
}
