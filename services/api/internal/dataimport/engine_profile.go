package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
)

// runPhase1 reads data/profile.json and applies allow-listed fields to users.
func (e *Engine) runPhase1(ctx context.Context, input ImportInput, manifest *Manifest) error {
	rc, err := input.Source.OpenDataStream("data/profile.json")
	if err != nil {
		// Profile file is optional.
		return nil
	}
	defer rc.Close()

	raw, err := io.ReadAll(rc)
	if err != nil {
		return fmt.Errorf("read profile.json: %w", err)
	}

	profile, err := decodeProfile(raw)
	if err != nil {
		return fmt.Errorf("decode profile.json: %w", err)
	}

	// Build SET clause from allow-listed fields that are present in the export.
	setClauses := make([]string, 0, len(profileAllowList))
	args := make([]any, 0, len(profileAllowList)+2)
	args = append(args, input.TargetUserID) // $1

	n := 2
	for _, col := range profileAllowList {
		val, ok := profile[col]
		if !ok {
			continue
		}
		setClauses = append(setClauses, fmt.Sprintf("%s = $%d", pgx.Identifier{col}.Sanitize(), n))
		args = append(args, val)
		n++
	}

	if len(setClauses) == 0 {
		return nil
	}

	// Also reset deleted_at so soft-deleted accounts are restored.
	setClauses = append(setClauses, "deleted_at = NULL")

	query := fmt.Sprintf(
		"UPDATE users SET %s WHERE id = $1",
		strings.Join(setClauses, ", "),
	)

	if _, err := e.DB.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update users profile: %w", err)
	}

	return nil
}

func decodeProfile(raw []byte) (map[string]any, error) {
	var profile map[string]any
	objectErr := json.Unmarshal(raw, &profile)
	if objectErr == nil {
		return profile, nil
	}

	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, objectErr
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if len(rows) > 1 {
		return nil, fmt.Errorf("expected one user row, got %d", len(rows))
	}
	return rows[0], nil
}
