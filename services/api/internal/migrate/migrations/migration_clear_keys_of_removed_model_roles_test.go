package migrations_test

import "testing"

func TestMigration_ClearKeysOfRemovedModelRoles_KeepsCurrentRoles(t *testing.T) {
	up, _ := migrationSQLFilesByTopic(t, "clear_keys_of_removed_model_roles")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, `DELETE FROM llm_system_config`)
	recordingsViewExec(t, tx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, api_key_enc)
		SELECT role, 'openai', 'https://models.example.com', 'key-' || role
		FROM unnest(ARRAY['default', 'vlm', 'tool_agent', 'document_extract', 'markdown_extract', 'vision']) role`)

	// Running it again must not change anything either.
	for range 2 {
		recordingsViewExec(t, tx, up)
	}

	var keys string
	if err := tx.QueryRow(t.Context(), `
		SELECT string_agg(role || '=' || COALESCE(api_key_enc, ''), ' ' ORDER BY role)
		FROM llm_system_config`).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	const want = "default= document_extract=key-document_extract markdown_extract=key-markdown_extract " +
		"tool_agent=key-tool_agent vision=key-vision vlm="
	if keys != want {
		t.Errorf("model keys = %q, want %q", keys, want)
	}
}
