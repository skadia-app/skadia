package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// AgentAccess holds the stored rights of one agent access. The lists can name
// scopes and tools this version does not know, for example after an import;
// the reader decides what they mean.
type AgentAccess struct {
	ReadScopes        []string
	WriteEnabled      bool
	AllowedWriteTools []string
}

// GetAssistantAccess returns the rights the user stored for the assistant, or
// nil when there are none and the defaults apply.
func (db *DB) GetAssistantAccess(ctx context.Context, userID string) (*AgentAccess, error) {
	var access *AgentAccess
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		access, err = AssistantAccessTx(ctx, tx, userID)
		return err
	})
	return access, err
}

// AssistantAccessTx reads the stored rights within a transaction of the
// account. A caller that holds a connection needs no second one that way.
func AssistantAccessTx(ctx context.Context, tx pgx.Tx, userID string) (*AgentAccess, error) {
	access, err := scanAgentAccess(tx.QueryRow(ctx, `
		SELECT read_scopes, write_enabled, allowed_write_tools
		FROM agent_accesses
		WHERE user_id = $1 AND kind = 'assistant'`, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get assistant access: %w", err)
	}
	return access, nil
}

// SaveAssistantAccess replaces the rights the user stored for the assistant.
func (db *DB) SaveAssistantAccess(ctx context.Context, userID string, access AgentAccess) error {
	scopes, err := json.Marshal(nonNil(access.ReadScopes))
	if err != nil {
		return fmt.Errorf("marshal read scopes: %w", err)
	}
	tools, err := json.Marshal(nonNil(access.AllowedWriteTools))
	if err != nil {
		return fmt.Errorf("marshal write tools: %w", err)
	}
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_accesses (user_id, kind, read_scopes, write_enabled, allowed_write_tools)
			VALUES ($1, 'assistant', $2::jsonb, $3, $4::jsonb)
			ON CONFLICT (user_id) WHERE kind = 'assistant' DO UPDATE
			SET read_scopes = EXCLUDED.read_scopes,
			    write_enabled = EXCLUDED.write_enabled,
			    allowed_write_tools = EXCLUDED.allowed_write_tools,
			    updated_at = now()`, userID, scopes, access.WriteEnabled, tools)
		return err
	})
	if err != nil {
		return fmt.Errorf("save assistant access: %w", err)
	}
	return nil
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func scanAgentAccess(row pgx.Row) (*AgentAccess, error) {
	var access AgentAccess
	var scopes, tools []byte
	if err := row.Scan(&scopes, &access.WriteEnabled, &tools); err != nil {
		return nil, err
	}
	var err error
	if access.ReadScopes, err = textElements(scopes); err != nil {
		return nil, fmt.Errorf("read scopes: %w", err)
	}
	if access.AllowedWriteTools, err = textElements(tools); err != nil {
		return nil, fmt.Errorf("allowed write tools: %w", err)
	}
	return &access, nil
}

// textElements returns the texts of a JSON array and leaves out everything
// else. One odd element must not take away the other rights.
func textElements(raw []byte) ([]string, error) {
	var elements []any
	if err := json.Unmarshal(raw, &elements); err != nil {
		return nil, err
	}
	out := []string{}
	for _, element := range elements {
		if text, ok := element.(string); ok {
			out = append(out, text)
		}
	}
	return out, nil
}
