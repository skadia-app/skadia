package migrations_test

import (
	"os"
	"strings"
	"testing"
)

func TestMigration_ChatUserPreferencesAgentControlsSQLDefinesRLS(t *testing.T) {
	body, err := os.ReadFile("000365_chat_user_preferences_agent_controls.up.sql")
	if err != nil {
		t.Fatalf("read chat user preferences migration: %v", err)
	}
	sql := string(body)
	for _, want := range []string{
		"CREATE TABLE chat_user_preferences",
		"chat_expose_document_extracted_data BOOLEAN NOT NULL DEFAULT false",
		"chat_write_tools_enabled BOOLEAN NOT NULL DEFAULT false",
		"chat_allowed_write_tools JSONB NOT NULL DEFAULT '[]'::jsonb",
		"CHECK (jsonb_typeof(chat_allowed_write_tools) = 'array')",
		"FORCE ROW LEVEL SECURITY",
		"GRANT SELECT ON chat_user_preferences TO skadia_readonly",
		"current_setting('app.current_user_id', true)",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("migration SQL missing %q", want)
		}
	}
}
