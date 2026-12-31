package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const llmConfigColumns = `role, backend_type, api_base, model_name, context_window,
	api_key_enc IS NOT NULL, enabled, capability_flags, eval_status, eval_report,
	updated_at, revision, reasoning_effort`

func scanLLMConfig(row pgx.Row, encryptedKey *string) (model.LLMSystemConfig, error) {
	var c model.LLMSystemConfig
	dest := []any{&c.Role, &c.BackendType, &c.APIBase, &c.ModelName,
		&c.ContextWindow, &c.HasAPIKey, &c.Enabled, &c.CapabilityFlags,
		&c.EvalStatus, &c.EvalReport, &c.UpdatedAt, &c.Revision, &c.ReasoningEffort}
	if encryptedKey != nil {
		dest = append(dest, encryptedKey)
	}
	if err := row.Scan(dest...); err != nil {
		return model.LLMSystemConfig{}, err
	}
	if c.EvalReport == nil {
		c.EvalReport = map[string]any{}
	}
	return c, nil
}

// GetLLMSystemConfig reads the model settings of the instance. They belong to
// no account, so the read runs as the settings purpose for every caller.
func (db *DB) GetLLMSystemConfig(ctx context.Context) ([]model.LLMSystemConfig, error) {
	rows, err := db.Pool.Query(dbaccount.System(ctx, dbaccount.Settings), `SELECT `+llmConfigColumns+` FROM llm_system_config ORDER BY role`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var configs []model.LLMSystemConfig
	for rows.Next() {
		c, err := scanLLMConfig(rows, nil)
		if err != nil {
			return nil, err
		}
		if model.IsValidLLMRole(c.Role) {
			configs = append(configs, c)
		}
	}
	return configs, rows.Err()
}

// GetLLMRole binds the encrypted credential to the same snapshot as its
// endpoint and revision. The credential stays outside the public config.
// The read runs as the settings purpose, as in GetLLMSystemConfig.
func (db *DB) GetLLMRole(ctx context.Context, role string) (model.LLMSystemConfig, string, error) {
	var enc string
	c, err := scanLLMConfig(db.Pool.QueryRow(dbaccount.System(ctx, dbaccount.Settings),
		`SELECT `+llmConfigColumns+`, COALESCE(api_key_enc, '') FROM llm_system_config WHERE role = $1`, role), &enc)
	return c, enc, err
}

func lockLLMRole(ctx context.Context, tx pgx.Tx, role string) (model.LLMSystemConfig, error) {
	return scanLLMConfig(tx.QueryRow(ctx,
		`SELECT `+llmConfigColumns+` FROM llm_system_config WHERE role = $1 FOR UPDATE`, role), nil)
}

var ErrLLMKeyOriginChanged = errors.New("api_key_state must be set or clear when backend_type or api_base changes from a role with a stored key")

// Keep first-time inserts consistent with the built-in role seeds. Updates
// preserve the installed capability flags, including any custom selection.
func defaultLLMCapabilities(role string) []string {
	switch role {
	case model.LLMRoleToolAgent:
		return []string{"streaming_chat", "tool_calls", "json_args", "german_answers", "sql_readonly", "write_preview"}
	case model.LLMRoleDocumentExtract:
		return []string{"document_extract", "json_extract", "long_context"}
	case model.LLMRoleMarkdownExtract:
		return []string{"markdown_extract", "table_preservation"}
	case model.LLMRoleVision:
		return []string{"vision"}
	default:
		return []string{}
	}
}

func (db *DB) UpsertLLMSystemConfig(ctx context.Context, role string, update model.LLMSystemConfigUpdate, encryptedKey *string) error {
	keyState := update.APIKeyState
	if keyState == "" {
		keyState = model.LLMAPIKeyStateUnchanged
	}
	if !model.IsValidLLMBackendType(update.BackendType) {
		return fmt.Errorf("invalid LLM backend_type %q", update.BackendType)
	}
	if effort := update.ReasoningEffort.Value; effort != nil && !model.IsValidLLMReasoningEffort(update.BackendType, *effort) {
		return fmt.Errorf("invalid reasoning_effort for backend_type")
	}
	if !model.IsValidLLMAPIKeyState(keyState) {
		return fmt.Errorf("invalid LLM api_key_state")
	}
	if keyState == model.LLMAPIKeyStateSet && encryptedKey == nil {
		return fmt.Errorf("api_key is required when api_key_state is set")
	}
	if update.BackendType == model.LLMBackendDisabled {
		keyState = model.LLMAPIKeyStateClear
		update.ContextWindow = model.OptionalNull[int]()
		update.ReasoningEffort.Set = true
	}
	if keyState != model.LLMAPIKeyStateSet {
		encryptedKey = nil
	}

	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		current, err := lockLLMRole(ctx, tx, role)
		if errors.Is(err, pgx.ErrNoRows) && update.Revision == nil {
			// A concurrent insert cannot be locked by the preceding SELECT.
			// Report a conflict instead of updating an unseen destination.
			var inserted string
			return tx.QueryRow(ctx, `INSERT INTO llm_system_config
				(role, backend_type, api_base, model_name, context_window, reasoning_effort, api_key_enc, enabled, capability_flags)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
				ON CONFLICT (role) DO NOTHING RETURNING role`,
				role, update.BackendType, update.APIBase, update.ModelName, update.ContextWindow.Value,
				update.ReasoningEffort.Value, encryptedKey, update.Enabled, defaultLLMCapabilities(role)).Scan(&inserted)
		}
		if err != nil {
			return err
		}
		if update.Revision != nil && current.Revision != *update.Revision {
			return pgx.ErrNoRows
		}

		backendChanged := current.BackendType != update.BackendType
		endpointChanged := backendChanged || !model.SameLLMAPIBase(current.APIBase, update.APIBase)
		if endpointChanged && current.HasAPIKey && keyState == model.LLMAPIKeyStateUnchanged {
			return ErrLLMKeyOriginChanged
		}
		if !update.ContextWindow.Set {
			update.ContextWindow.Value = current.ContextWindow
		}
		if !backendChanged && !update.ReasoningEffort.Set {
			update.ReasoningEffort.Value = current.ReasoningEffort
		}
		resetAll := !update.Enabled || endpointChanged || keyState != model.LLMAPIKeyStateUnchanged ||
			!sameLLMValue(current.ReasoningEffort, update.ReasoningEffort.Value)
		resetPrimary := resetAll || current.Enabled != update.Enabled ||
			!sameLLMValue(current.ModelName, update.ModelName) || !sameLLMValue(current.ContextWindow, update.ContextWindow.Value)
		_, err = tx.Exec(ctx, `UPDATE llm_system_config SET
			backend_type=$2, api_base=$3, model_name=$4, context_window=$5, reasoning_effort=$6,
			api_key_enc=CASE WHEN $7 THEN api_key_enc ELSE $8 END, enabled=$9,
			eval_status=CASE WHEN $10 THEN 'untested' ELSE eval_status END,
			eval_report=CASE
				WHEN $11 THEN '{}'::jsonb
				WHEN NOT $10 THEN eval_report
				WHEN eval_report ? 'model_evals' THEN jsonb_build_object('model_evals',eval_report->'model_evals')
				ELSE '{}'::jsonb END,
			updated_at=NOW()
			WHERE role=$1`, role, update.BackendType, update.APIBase, update.ModelName, update.ContextWindow.Value,
			update.ReasoningEffort.Value, keyState == model.LLMAPIKeyStateUnchanged, encryptedKey, update.Enabled, resetPrimary, resetAll)
		return err
	})
}

func sameLLMValue[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// SaveLLMEvaluation stores only a completed evaluation of the same role
// revision. An alternate result never changes the primary approval.
func (db *DB) SaveLLMEvaluation(ctx context.Context, role, status string, report any, alternate bool, revision int64, guard func(context.Context, pgx.Tx) error) error {
	if status != model.LLMEvalStatusPassed && status != model.LLMEvalStatusFailed {
		return fmt.Errorf("invalid evaluation status")
	}
	return db.saveLLMReport(ctx, role, status, report, alternate, []int64{revision}, guard)
}

func (db *DB) UpdateLLMEvalWaiver(ctx context.Context, role string, report any, revision ...int64) error {
	return db.saveLLMReport(ctx, role, model.LLMEvalStatusWaived, report, false, revision, nil)
}

func (db *DB) saveLLMReport(ctx context.Context, role, status string, report any, alternate bool, revision []int64, guard func(context.Context, pgx.Tx) error) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var incoming map[string]any
	if err := json.Unmarshal(raw, &incoming); err != nil {
		return err
	}
	if incoming == nil {
		return fmt.Errorf("missing evaluation report")
	}
	incoming["status"] = status
	delete(incoming, "model_evals")
	return db.editLLMEvaluation(ctx, role, revision, guard, func(c *model.LLMSystemConfig) error {
		if status == model.LLMEvalStatusWaived && c.EvalStatus != model.LLMEvalStatusFailed {
			return pgx.ErrNoRows
		}
		if backend := modelEvalFieldString(incoming, "backend_type"); backend != "" && backend != c.BackendType {
			return pgx.ErrNoRows
		}
		// A failed primary run also supersedes earlier approvals of this
		// identity as an alternate, even after the primary changes again.
		if alternate || status == model.LLMEvalStatusFailed {
			items, _ := c.EvalReport["model_evals"].([]any)
			kept := make([]any, 0, len(items)+1)
			for _, item := range items {
				if existing, ok := item.(map[string]any); !ok || !c.SameModelEval(existing, incoming) {
					kept = append(kept, item)
				}
			}
			if alternate {
				c.EvalReport["model_evals"] = append(kept, incoming)
				return nil
			}
			if len(kept) != len(items) {
				c.EvalReport["model_evals"] = kept
			}
		}
		if name := modelEvalFieldString(incoming, "model_name"); name != "" && (c.ModelName == nil || name != strings.TrimSpace(*c.ModelName)) {
			return pgx.ErrNoRows
		}
		if existing, ok := c.EvalReport["model_evals"]; ok {
			incoming["model_evals"] = existing
		}
		c.EvalStatus, c.EvalReport = status, incoming
		return nil
	})
}

func (db *DB) DeleteLLMModelEvalResult(ctx context.Context, role, modelName string, revision ...int64) error {
	target := strings.TrimSpace(modelName)
	if target == "" {
		return fmt.Errorf("model_name is required")
	}
	return db.editLLMEvaluation(ctx, role, revision, nil, func(c *model.LLMSystemConfig) error {
		items, ok := c.EvalReport["model_evals"].([]any)
		if ok {
			kept := make([]any, 0, len(items))
			for _, item := range items {
				if rec, ok := item.(map[string]any); ok && modelEvalFieldString(rec, "model_name") != target {
					kept = append(kept, rec)
				}
			}
			c.EvalReport["model_evals"] = kept
		}
		return nil
	})
}

func (db *DB) editLLMEvaluation(ctx context.Context, role string, revision []int64, guard func(context.Context, pgx.Tx) error, edit func(*model.LLMSystemConfig) error) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// Always lock the lease before the role. Its expiry can pass while
		// waiting for the role lock or preparing a large merged report.
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		current, err := lockLLMRole(ctx, tx, role)
		if err != nil {
			return err
		}
		if len(revision) > 1 || len(revision) == 1 && current.Revision != revision[0] {
			return pgx.ErrNoRows
		}
		if err := edit(&current); err != nil {
			return err
		}
		merged, err := json.Marshal(current.EvalReport)
		if err != nil {
			return err
		}
		if guard != nil {
			if err := guard(ctx, tx); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE llm_system_config
			SET eval_status=$2, eval_report=$3::jsonb, updated_at=NOW()
			WHERE role=$1 AND revision=$4`, role, current.EvalStatus, merged, current.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return pgx.ErrNoRows
		}
		return ctx.Err()
	})
}

func modelEvalFieldString(rec map[string]any, key string) string {
	if s, ok := rec[key].(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	identity, _ := rec["identity"].(map[string]any)
	s, _ := identity[key].(string)
	return strings.TrimSpace(s)
}

func (db *DB) GetLLMUserConfig(ctx context.Context, userID string) ([]model.LLMUserConfig, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT user_id, role, model_name FROM llm_user_config WHERE user_id = $1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var configs []model.LLMUserConfig
	for rows.Next() {
		var c model.LLMUserConfig
		if err := rows.Scan(&c.UserID, &c.Role, &c.ModelName); err != nil {
			return nil, err
		}
		configs = append(configs, c)
	}
	return configs, rows.Err()
}

func (db *DB) UpsertLLMUserConfig(ctx context.Context, userID, role string, modelName *string) error {
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO llm_user_config (user_id, role, model_name)
		 VALUES ($1, $2, $3)
		 ON CONFLICT (user_id, role) DO UPDATE SET model_name = EXCLUDED.model_name`,
		userID, role, modelName)
	return err
}

func (db *DB) GetMLUserSetting(ctx context.Context, userID, key string) ([]byte, error) {
	var value []byte
	err := db.Pool.QueryRow(ctx,
		`SELECT value_json FROM ml_user_settings WHERE user_id = $1 AND setting_key = $2`,
		userID, key,
	).Scan(&value)
	return value, err
}
