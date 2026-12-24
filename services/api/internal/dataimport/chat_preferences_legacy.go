package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"
)

// legacyAssistantScopes are the read scopes of an account from before they
// could be chosen, when the assistant read every data area. The list is fixed
// like in the agent_accesses migration: scopes added later do not belong to
// an old archive.
var legacyAssistantScopes = []string{"activities", "health", "gear", "documents", "photos", "planning", "routes", "tags", "sql"}

// convertLegacyChatPreferences turns the chat settings of an archive from
// before agent_accesses into the access of the assistant. Newer archives
// carry the table itself. An old archive cannot tell which areas were closed,
// so rights the account already has stay as they are.
func convertLegacyChatPreferences(ctx context.Context, pool *pgxpool.Pool, source Source, userID string, result *ImportResult) error {
	const legacyFile = "data/chat_user_preferences.json"
	files, err := source.ListFiles()
	if err != nil {
		return fmt.Errorf("list archive files: %w", err)
	}
	if !slices.Contains(files, legacyFile) || slices.Contains(files, "data/agent_accesses.json") {
		return nil
	}
	file, err := source.OpenDataStream(legacyFile)
	if err != nil {
		return fmt.Errorf("open chat settings: %w", err)
	}
	defer file.Close()
	var rows []struct {
		DocumentText bool            `json:"chat_expose_document_extracted_data"`
		WriteEnabled bool            `json:"chat_write_tools_enabled"`
		WriteTools   json.RawMessage `json:"chat_allowed_write_tools"`
		CreatedAt    *string         `json:"created_at"`
		UpdatedAt    *string         `json:"updated_at"`
	}
	if err := json.NewDecoder(file).Decode(&rows); err != nil {
		return fmt.Errorf("read chat settings: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	old := rows[0]
	scopes := slices.Clone(legacyAssistantScopes)
	if old.DocumentText {
		scopes = append(scopes, "documents_text")
	}
	var writeTools []any
	if json.Unmarshal(old.WriteTools, &writeTools) != nil || writeTools == nil {
		writeTools = []any{}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return err
	}
	stored, err := tx.Exec(ctx, `
		INSERT INTO agent_accesses (user_id, kind, read_scopes, write_enabled, allowed_write_tools, created_at, updated_at)
		VALUES ($1, 'assistant', $2, $3, $4, COALESCE($5::text::timestamptz, now()), COALESCE($6::text::timestamptz, now()))
		ON CONFLICT (user_id) WHERE kind = 'assistant' DO NOTHING`,
		userID, scopes, old.WriteEnabled, writeTools, old.CreatedAt, old.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store assistant access: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if stored.RowsAffected() == 0 {
		result.EntitiesSkipped++
		result.Warnings = append(result.Warnings, "chat settings of the archive skipped: the account keeps its own rights for the assistant")
		return nil
	}
	result.EntitiesImported++
	return nil
}
