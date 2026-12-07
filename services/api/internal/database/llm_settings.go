package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) GetLLMSystemConfig(ctx context.Context) ([]model.LLMSystemConfig, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT role, backend_type, api_base, model_name, context_window,
		        api_key_enc IS NOT NULL AS has_api_key, enabled,
		        capability_flags, eval_status, eval_report, updated_at
		 FROM llm_system_config ORDER BY role`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var configs []model.LLMSystemConfig
	for rows.Next() {
		var c model.LLMSystemConfig
		var evalReport []byte
		if err := rows.Scan(&c.Role, &c.BackendType, &c.APIBase, &c.ModelName,
			&c.ContextWindow, &c.HasAPIKey, &c.Enabled, &c.CapabilityFlags, &c.EvalStatus, &evalReport, &c.UpdatedAt); err != nil {
			return nil, err
		}
		if len(evalReport) > 0 {
			if err := json.Unmarshal(evalReport, &c.EvalReport); err != nil {
				return nil, err
			}
		}
		if c.EvalReport == nil {
			c.EvalReport = map[string]any{}
		}
		if !model.IsValidLLMRole(c.Role) {
			continue
		}
		configs = append(configs, c)
	}
	return configs, rows.Err()
}

func (db *DB) GetLLMAPIKeyEnc(ctx context.Context, role string) (string, error) {
	var enc *string
	err := db.Pool.QueryRow(ctx,
		`SELECT api_key_enc FROM llm_system_config WHERE role = $1`, role).Scan(&enc)
	if err != nil || enc == nil {
		return "", err
	}
	return *enc, nil
}

func (db *DB) UpsertLLMSystemConfig(ctx context.Context, role string, update model.LLMSystemConfigUpdate, encryptedKey *string) error {
	keyState := update.APIKeyState
	if keyState == "" {
		keyState = model.LLMAPIKeyStateUnchanged
	}
	if update.ContextWindow != nil {
		update.ContextWindowSet = true
	}
	if !model.IsValidLLMBackendType(update.BackendType) {
		return fmt.Errorf("invalid LLM backend_type %q", update.BackendType)
	}
	if !model.IsValidLLMAPIKeyState(keyState) {
		return fmt.Errorf("invalid LLM api_key_state %q", keyState)
	}
	if keyState == model.LLMAPIKeyStateSet && encryptedKey == nil {
		return fmt.Errorf("api_key is required when api_key_state is set")
	}
	if update.BackendType == model.LLMBackendDisabled {
		encryptedKey = nil
		keyState = model.LLMAPIKeyStateClear
		update.ContextWindow = nil
		update.ContextWindowSet = true
	}
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO llm_system_config (role, backend_type, api_base, model_name, context_window, api_key_enc, enabled, eval_status, eval_report, updated_at)
	 VALUES ($1, $2, $3, $4, $5, $6, $7, 'untested', '{}'::jsonb, NOW())
		 ON CONFLICT (role) DO UPDATE SET
		   eval_status = CASE
		     WHEN llm_system_config.backend_type IS DISTINCT FROM EXCLUDED.backend_type
			       OR llm_system_config.api_base IS DISTINCT FROM EXCLUDED.api_base
			       OR llm_system_config.model_name IS DISTINCT FROM EXCLUDED.model_name
				       OR ($9::boolean AND llm_system_config.context_window IS DISTINCT FROM EXCLUDED.context_window)
			       OR llm_system_config.enabled IS DISTINCT FROM EXCLUDED.enabled
			       OR $8 IN ('set', 'clear')
			     THEN 'untested'
			     ELSE llm_system_config.eval_status
			   END,
		   eval_report = CASE
		     WHEN NOT EXCLUDED.enabled OR $8 IN ('set', 'clear')
		       THEN '{}'::jsonb
		     WHEN llm_system_config.backend_type IS DISTINCT FROM EXCLUDED.backend_type
		       OR llm_system_config.api_base IS DISTINCT FROM EXCLUDED.api_base
		       OR llm_system_config.model_name IS DISTINCT FROM EXCLUDED.model_name
		       OR ($9::boolean AND llm_system_config.context_window IS DISTINCT FROM EXCLUDED.context_window)
		       OR llm_system_config.enabled IS DISTINCT FROM EXCLUDED.enabled
		     THEN CASE
		       WHEN COALESCE(llm_system_config.eval_report, '{}'::jsonb) ? 'model_evals'
		         THEN jsonb_build_object('model_evals', llm_system_config.eval_report->'model_evals')
		       ELSE '{}'::jsonb
		     END
		     ELSE llm_system_config.eval_report
		   END,
			   backend_type = EXCLUDED.backend_type,
			   api_base = EXCLUDED.api_base,
			   model_name = EXCLUDED.model_name,
			   context_window = CASE
			     WHEN $9::boolean THEN EXCLUDED.context_window
			     ELSE llm_system_config.context_window
			   END,
			   api_key_enc = CASE
			     WHEN $8 = 'set' THEN EXCLUDED.api_key_enc
			     WHEN $8 = 'clear' THEN NULL
			     ELSE llm_system_config.api_key_enc
			   END,
			   enabled = EXCLUDED.enabled,
			   updated_at = NOW()`,
		role, update.BackendType, update.APIBase, update.ModelName, update.ContextWindow, encryptedKey, update.Enabled, keyState, update.ContextWindowSet)
	return err
}

func (db *DB) UpdateLLMEvalResult(ctx context.Context, role, status string, report any) error {
	return db.updateLLMEvalResultLocked(ctx, role, "", status, report)
}

// UpdateLLMEvalWaiver records an admin waiver under FOR UPDATE only while
// eval_status is still "failed" and the role identity still matches.
func (db *DB) UpdateLLMEvalWaiver(ctx context.Context, role string, report any) error {
	return db.updateLLMEvalResultLocked(ctx, role, model.LLMEvalStatusFailed, model.LLMEvalStatusWaived, report)
}

func (db *DB) updateLLMEvalResultLocked(ctx context.Context, role, expectedStatus, status string, report any) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var nextReport map[string]any
	if err := json.Unmarshal(raw, &nextReport); err != nil {
		return err
	}
	if nextReport == nil {
		nextReport = map[string]any{}
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentBackendType string
	var currentModelName *string
	var currentEvalStatus string
	var existingRaw []byte
	err = tx.QueryRow(ctx,
		`SELECT backend_type, model_name, eval_status, eval_report
		 FROM llm_system_config
		 WHERE role = $1
		 FOR UPDATE`,
		role,
	).Scan(&currentBackendType, &currentModelName, &currentEvalStatus, &existingRaw)
	if err != nil {
		return err
	}

	if expectedStatus != "" && currentEvalStatus != expectedStatus {
		return pgx.ErrNoRows
	}

	// Preserve optimistic concurrency guard against concurrent config changes.
	if idBackend := evalReportNestedString(nextReport, "backend_type"); idBackend != "" && idBackend != currentBackendType {
		return pgx.ErrNoRows
	}
	if idModel := evalReportNestedString(nextReport, "model_name"); idModel != "" {
		if currentModelName == nil || strings.TrimSpace(*currentModelName) != idModel {
			return pgx.ErrNoRows
		}
	}

	if _, hasModelEvals := nextReport["model_evals"]; !hasModelEvals && len(existingRaw) > 0 {
		var existingReport map[string]any
		if err := json.Unmarshal(existingRaw, &existingReport); err != nil {
			return fmt.Errorf("unmarshal existing eval_report: %w", err)
		}
		if existingModelEvals, ok := existingReport["model_evals"]; ok {
			nextReport["model_evals"] = existingModelEvals
		}
	}

	merged, err := json.Marshal(nextReport)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE llm_system_config
		 SET eval_status = $2,
		     eval_report = $3::jsonb,
		     updated_at = NOW()
		 WHERE role = $1`,
		role, status, string(merged),
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *DB) UpdateLLMModelEvalResult(ctx context.Context, role string, report any) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var incoming map[string]any
	if err := json.Unmarshal(raw, &incoming); err != nil {
		return err
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existingRaw []byte
	if err := tx.QueryRow(ctx,
		`SELECT eval_report FROM llm_system_config WHERE role = $1 FOR UPDATE`,
		role,
	).Scan(&existingRaw); err != nil {
		return err
	}

	reportDoc := map[string]any{}
	if len(existingRaw) > 0 {
		if err := json.Unmarshal(existingRaw, &reportDoc); err != nil {
			return fmt.Errorf("unmarshal existing eval_report: %w", err)
		}
		if reportDoc == nil {
			reportDoc = map[string]any{}
		}
	}

	incomingKey := modelEvalIdentityKey(incoming)
	var kept []any
	if existingItems, ok := reportDoc["model_evals"].([]any); ok {
		kept = make([]any, 0, len(existingItems)+1)
		for _, item := range existingItems {
			rec, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if modelEvalIdentityKey(rec) == incomingKey {
				continue
			}
			kept = append(kept, rec)
		}
	}
	kept = append(kept, incoming)
	reportDoc["model_evals"] = kept

	merged, err := json.Marshal(reportDoc)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE llm_system_config
		 SET eval_report = $2::jsonb,
		     updated_at = NOW()
		 WHERE role = $1`,
		role, string(merged),
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *DB) DeleteLLMModelEvalResult(ctx context.Context, role, modelName string) error {
	target := strings.TrimSpace(modelName)
	if target == "" {
		return fmt.Errorf("model_name is required")
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var existingRaw []byte
	if err := tx.QueryRow(ctx,
		`SELECT eval_report FROM llm_system_config WHERE role = $1 FOR UPDATE`,
		role,
	).Scan(&existingRaw); err != nil {
		return err
	}

	reportDoc := map[string]any{}
	if len(existingRaw) > 0 {
		if err := json.Unmarshal(existingRaw, &reportDoc); err != nil {
			return fmt.Errorf("unmarshal existing eval_report: %w", err)
		}
		if reportDoc == nil {
			reportDoc = map[string]any{}
		}
	}

	existingItems, ok := reportDoc["model_evals"].([]any)
	if !ok {
		return tx.Commit(ctx)
	}
	kept := make([]any, 0, len(existingItems))
	for _, item := range existingItems {
		rec, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if modelEvalFieldString(rec, "model_name") == target {
			continue
		}
		kept = append(kept, rec)
	}
	reportDoc["model_evals"] = kept

	merged, err := json.Marshal(reportDoc)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE llm_system_config
		 SET eval_report = $2::jsonb,
		     updated_at = NOW()
		 WHERE role = $1`,
		role, string(merged),
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type modelEvalKey struct {
	role          string
	backendType   string
	apiBaseHost   string
	apiBasePath   string
	modelName     string
	contextWindow string
	suiteID       string
	suiteHash     string
}

func modelEvalIdentityKey(rec map[string]any) modelEvalKey {
	apiBasePath := modelEvalFieldString(rec, "api_base_path")
	if apiBasePath == "" {
		apiBasePath = "/v1"
	}
	cw := modelEvalFieldIntString(rec, "context_window")
	return modelEvalKey{
		role:          modelEvalFieldString(rec, "role"),
		backendType:   modelEvalFieldString(rec, "backend_type"),
		apiBaseHost:   modelEvalFieldString(rec, "api_base_host"),
		apiBasePath:   apiBasePath,
		modelName:     modelEvalFieldString(rec, "model_name"),
		contextWindow: cw,
		suiteID:       modelEvalFieldString(rec, "suite_id"),
		suiteHash:     modelEvalFieldString(rec, "suite_hash"),
	}
}

func evalReportNestedString(rec map[string]any, key string) string {
	identity, ok := rec["identity"].(map[string]any)
	if !ok {
		return ""
	}
	if s, ok := identity[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func modelEvalFieldString(rec map[string]any, key string) string {
	if s, ok := rec[key].(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return evalReportNestedString(rec, key)
}

func modelEvalFieldIntString(rec map[string]any, key string) string {
	if val, ok := rec[key]; ok {
		if s := anyIntToString(val); s != "" {
			return s
		}
	}
	if identity, ok := rec["identity"].(map[string]any); ok {
		if val, ok := identity[key]; ok {
			if s := anyIntToString(val); s != "" {
				return s
			}
		}
	}
	return "0"
}

func anyIntToString(val any) string {
	switch v := val.(type) {
	case float64:
		return strconv.Itoa(int(v))
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case string:
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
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
