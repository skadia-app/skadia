package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// runPhase1 reads data/profile.json and applies allow-listed fields to users.
func (e *Engine) runPhase1(ctx context.Context, input ImportInput, manifest *Manifest) (*restoredMapViewport, error) {
	rc, err := input.Source.OpenDataStream("data/profile.json")
	if err != nil {
		// Profile file is optional.
		return nil, nil
	}
	defer rc.Close()

	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read profile.json: %w", err)
	}

	profile, err := decodeProfile(raw)
	if err != nil {
		return nil, fmt.Errorf("decode profile.json: %w", err)
	}

	var pending *restoredMapViewport
	// Validate before applying any profile fields. Old exports without the field
	// preserve the target preference; explicit null clears it.
	if value, present := profile["map_viewport"]; present {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("invalid map viewport in profile")
		}
		viewport, err := model.ParseMapViewport(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid map viewport in profile")
		}
		if viewport == nil {
			profile["map_viewport"] = nil
		} else {
			// Numeric own-layer IDs belong to the source installation. Until Phase 2
			// proves a target-owned replacement, keep the position with a neutral base.
			pending = newRestoredMapViewport(viewport)
			if pending != nil {
				viewport = &pending.fallback
			}
			normalized, err := json.Marshal(viewport)
			if err != nil {
				return nil, fmt.Errorf("encode map viewport in profile")
			}
			profile["map_viewport"] = normalized
		}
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
		return nil, nil
	}

	// Also reset deleted_at so soft-deleted accounts are restored.
	setClauses = append(setClauses, "deleted_at = NULL")

	query := fmt.Sprintf(
		"UPDATE users SET %s WHERE id = $1",
		strings.Join(setClauses, ", "),
	)

	if _, err := e.DB.Exec(ctx, query, args...); err != nil {
		return nil, fmt.Errorf("update users profile: %w", err)
	}

	return pending, nil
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
