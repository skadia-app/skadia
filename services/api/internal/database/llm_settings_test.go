package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSaveLLMEvaluationStoresStatusAndReport(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'candidate-model', true, 'untested', '{}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	report := map[string]any{
		"status":       model.LLMEvalStatusFailed,
		"failed_cases": []string{"tool_single_call"},
	}
	if err := db.SaveLLMEvaluation(ctx, model.LLMRoleToolAgent, model.LLMEvalStatusFailed, report, false, readLLMRole(t, db, model.LLMRoleToolAgent).Revision, nil); err != nil {
		t.Fatalf("SaveLLMEvaluation: %v", err)
	}

	var status string
	var raw []byte
	if err := pool.QueryRow(ctx, `
		SELECT eval_status, eval_report
		FROM llm_system_config
		WHERE role = 'tool_agent'
	`).Scan(&status, &raw); err != nil {
		t.Fatalf("query eval result: %v", err)
	}
	if status != model.LLMEvalStatusFailed {
		t.Fatalf("status = %q, want failed", status)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if stored["status"] != model.LLMEvalStatusFailed {
		t.Fatalf("report = %#v, want failed status", stored)
	}
}

func TestSaveLLMAlternativeEvaluationPersistsAndReplacesOverrideRecord(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	systemReport, err := json.Marshal(map[string]any{"identity": map[string]any{
		"role":          model.LLMRoleToolAgent,
		"backend_type":  model.LLMBackendLlamaServer,
		"api_base_host": "llm.example",
		"model_name":    "system-model",
		"suite_id":      model.LLMEvalSuiteID,
		"suite_hash":    model.LLMEvalSuiteHash,
	}})
	if err != nil {
		t.Fatalf("marshal system report: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'system-model', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, string(systemReport)); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	report := map[string]any{
		"status": model.LLMEvalStatusPassed,
		"identity": map[string]any{
			"role":          model.LLMRoleToolAgent,
			"backend_type":  model.LLMBackendLlamaServer,
			"api_base_host": "llm.example",
			"model_name":    "user-model",
			"suite_id":      model.LLMEvalSuiteID,
			"suite_hash":    model.LLMEvalSuiteHash,
		},
		"cases": []any{map[string]any{"id": "tool", "passed": true}},
	}
	if err := db.SaveLLMEvaluation(ctx, model.LLMRoleToolAgent, model.LLMEvalStatusPassed, report, true, readLLMRole(t, db, model.LLMRoleToolAgent).Revision, nil); err != nil {
		t.Fatalf("SaveLLMAlternativeEvaluation passed: %v", err)
	}
	report["status"] = model.LLMEvalStatusFailed
	if err := db.SaveLLMEvaluation(ctx, model.LLMRoleToolAgent, model.LLMEvalStatusFailed, report, true, readLLMRole(t, db, model.LLMRoleToolAgent).Revision, nil); err != nil {
		t.Fatalf("SaveLLMAlternativeEvaluation replacement: %v", err)
	}

	configs, err := db.GetLLMSystemConfig(ctx)
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	var cfg *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			cfg = &configs[i]
			break
		}
	}
	if cfg == nil {
		t.Fatal("tool_agent config missing")
	}
	records, ok := cfg.EvalReport["model_evals"].([]any)
	if !ok || len(records) != 1 {
		t.Fatalf("model_evals = %#v, want one replacement record", cfg.EvalReport["model_evals"])
	}
	record := records[0].(map[string]any)
	if record["status"] != model.LLMEvalStatusFailed {
		t.Fatalf("model eval status = %#v, want failed replacement", record["status"])
	}
}

func TestGetLLMSystemConfigFiltersLegacyRoles(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, enabled)
		VALUES ('vlm', 'ollama', true), ('default', 'ollama', true)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			enabled = EXCLUDED.enabled
	`); err != nil {
		t.Fatalf("seed legacy roles: %v", err)
	}

	configs, err := db.GetLLMSystemConfig(ctx)
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	for _, cfg := range configs {
		if cfg.Role == "vlm" || cfg.Role == "default" {
			t.Fatalf("GetLLMSystemConfig returned stale legacy role %#v", cfg)
		}
	}
}

func TestUpsertLLMSystemConfigResetsEvalOnIdentityChange(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	apiBase := "http://llm.example/v1"
	modelName := "candidate-model"

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', $1, $2, true, 'passed', '{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.example","model_name":"candidate-model"}}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, apiBase, modelName); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	newModel := "different-model"
	if err := db.UpsertLLMSystemConfig(ctx, model.LLMRoleToolAgent, model.LLMSystemConfigUpdate{
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &newModel,
		Enabled:     true,
	}, nil); err != nil {
		t.Fatalf("UpsertLLMSystemConfig: %v", err)
	}

	var status string
	var raw []byte
	if err := pool.QueryRow(ctx, `
		SELECT eval_status, eval_report
		FROM llm_system_config
		WHERE role = 'tool_agent'
	`).Scan(&status, &raw); err != nil {
		t.Fatalf("query eval result: %v", err)
	}
	if status != model.LLMEvalStatusUntested {
		t.Fatalf("status = %q, want untested", status)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("eval report = %#v, want reset empty object", stored)
	}
}

func TestUpsertLLMSystemConfigStoresContextWindowAndResetsEval(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	apiBase := "http://llm.example/v1"
	modelName := "candidate-model"

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', $1, $2, true, 'passed', '{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.example","model_name":"candidate-model","suite_id":"legacy","suite_hash":"legacy"}}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			context_window = NULL,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, apiBase, modelName); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	contextWindow := 16000
	if err := db.UpsertLLMSystemConfig(ctx, model.LLMRoleToolAgent, model.LLMSystemConfigUpdate{
		BackendType:   "llama_server",
		APIBase:       &apiBase,
		ModelName:     &modelName,
		ContextWindow: model.OptionalValue(contextWindow),
		APIKeyState:   model.LLMAPIKeyStateUnchanged,
		Enabled:       true,
	}, nil); err != nil {
		t.Fatalf("UpsertLLMSystemConfig: %v", err)
	}

	configs, err := db.GetLLMSystemConfig(ctx)
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	var cfg *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			cfg = &configs[i]
			break
		}
	}
	if cfg == nil || cfg.ContextWindow == nil || *cfg.ContextWindow != contextWindow {
		t.Fatalf("context_window = %#v, want %d", cfg, contextWindow)
	}
	if cfg.EvalStatus != model.LLMEvalStatusUntested {
		t.Fatalf("eval status = %q, want untested", cfg.EvalStatus)
	}
	if len(cfg.EvalReport) != 0 {
		t.Fatalf("eval report = %#v, want reset empty object", cfg.EvalReport)
	}
}

func TestUpsertLLMSystemConfigClearsHiddenKeyWhenDisabled(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	apiBase := "http://llm.example/v1"
	modelName := "candidate-model"

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, api_key_enc, enabled)
		VALUES ('tool_agent', 'llama_server', $1, $2, 'encrypted-key', true)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = EXCLUDED.api_key_enc,
			enabled = EXCLUDED.enabled
	`, apiBase, modelName); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	if err := db.UpsertLLMSystemConfig(ctx, model.LLMRoleToolAgent, model.LLMSystemConfigUpdate{
		BackendType: model.LLMBackendDisabled,
		APIKeyState: model.LLMAPIKeyStateUnchanged,
		Enabled:     false,
	}, nil); err != nil {
		t.Fatalf("UpsertLLMSystemConfig disabled: %v", err)
	}

	var hasKey bool
	if err := pool.QueryRow(ctx, `
		SELECT api_key_enc IS NOT NULL
		FROM llm_system_config
		WHERE role = 'tool_agent'
	`).Scan(&hasKey); err != nil {
		t.Fatalf("query key state: %v", err)
	}
	if hasKey {
		t.Fatal("api_key_enc is still set after disabling role")
	}
}

func TestUpsertLLMSystemConfigClearsAPIKeyExplicitly(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()
	apiBase := "http://llm.example/v1"
	modelName := "candidate-model"

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, api_key_enc, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', $1, $2, 'encrypted-key', true, 'passed', '{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.example","model_name":"candidate-model","suite_id":"legacy","suite_hash":"legacy"}}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = EXCLUDED.api_key_enc,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, apiBase, modelName); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	if err := db.UpsertLLMSystemConfig(ctx, model.LLMRoleToolAgent, model.LLMSystemConfigUpdate{
		BackendType: "llama_server",
		APIBase:     &apiBase,
		ModelName:   &modelName,
		APIKeyState: model.LLMAPIKeyStateClear,
		Enabled:     true,
	}, nil); err != nil {
		t.Fatalf("UpsertLLMSystemConfig clear key: %v", err)
	}

	var hasKey bool
	var status string
	if err := pool.QueryRow(ctx, `
		SELECT api_key_enc IS NOT NULL, eval_status
		FROM llm_system_config
		WHERE role = 'tool_agent'
	`).Scan(&hasKey, &status); err != nil {
		t.Fatalf("query key state: %v", err)
	}
	if hasKey {
		t.Fatal("api_key_enc is still set after explicit clear")
	}
	if status != model.LLMEvalStatusUntested {
		t.Fatalf("eval status = %q, want reset to untested after key clear", status)
	}
}

func TestDeleteLLMModelEvalResultRemovesMatchingAndHandlesEmptyReport(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'system-model', true, 'passed', '{}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = '{}'::jsonb
	`); err != nil {
		t.Fatalf("seed empty eval_report: %v", err)
	}

	// Deleting from an empty eval_report (no model_evals key) must not error.
	if err := db.DeleteLLMModelEvalResult(ctx, model.LLMRoleToolAgent, "missing-model"); err != nil {
		t.Fatalf("DeleteLLMModelEvalResult on empty report: %v", err)
	}

	// Add two alternate models and delete one.
	for _, m := range []string{"alt-a", "alt-b"} {
		if err := db.SaveLLMEvaluation(ctx, model.LLMRoleToolAgent, model.LLMEvalStatusPassed, map[string]any{
			"status": model.LLMEvalStatusPassed,
			"identity": map[string]any{
				"role":          model.LLMRoleToolAgent,
				"backend_type":  model.LLMBackendLlamaServer,
				"api_base_host": "llm.example",
				"model_name":    m,
				"suite_id":      model.LLMEvalSuiteID,
				"suite_hash":    model.LLMEvalSuiteHash,
			},
		}, true, readLLMRole(t, db, model.LLMRoleToolAgent).Revision, nil); err != nil {
			t.Fatalf("SaveLLMAlternativeEvaluation(%s): %v", m, err)
		}
	}

	if err := db.DeleteLLMModelEvalResult(ctx, model.LLMRoleToolAgent, "alt-a"); err != nil {
		t.Fatalf("DeleteLLMModelEvalResult(alt-a): %v", err)
	}

	configs, err := db.GetLLMSystemConfig(ctx)
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	var cfg *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			cfg = &configs[i]
			break
		}
	}
	if cfg == nil {
		t.Fatal("tool_agent missing")
	}
	items, ok := cfg.EvalReport["model_evals"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("model_evals = %#v, want 1 remaining item", cfg.EvalReport["model_evals"])
	}
	if got := modelEvalFieldString(items[0].(map[string]any), "model_name"); got != "alt-b" {
		t.Fatalf("remaining model_name = %q, want alt-b", got)
	}
}

func TestSaveLLMEvaluationGuardsAndWaiverStatusCheck(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'primary-model', true, 'failed', '{"model_evals":[{"status":"passed","identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.example","model_name":"alt-keep"}}]}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`); err != nil {
		t.Fatalf("seed tool_agent: %v", err)
	}

	// Identity mismatch on model_name must return pgx.ErrNoRows without overwriting.
	err := db.SaveLLMEvaluation(ctx, model.LLMRoleToolAgent, model.LLMEvalStatusPassed, map[string]any{
		"status": model.LLMEvalStatusPassed,
		"identity": map[string]any{
			"role":         model.LLMRoleToolAgent,
			"backend_type": model.LLMBackendLlamaServer,
			"model_name":   "different-model",
		},
	}, false, readLLMRole(t, db, model.LLMRoleToolAgent).Revision, nil)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("SaveLLMEvaluation mismatch err = %v, want pgx.ErrNoRows", err)
	}

	// Waiver succeeds while eval_status == failed and preserves model_evals.
	if err := db.UpdateLLMEvalWaiver(ctx, model.LLMRoleToolAgent, map[string]any{
		"status":       model.LLMEvalStatusWaived,
		"admin_reason": "verified",
		"identity": map[string]any{
			"role":         model.LLMRoleToolAgent,
			"backend_type": model.LLMBackendLlamaServer,
			"model_name":   "primary-model",
		},
	}); err != nil {
		t.Fatalf("UpdateLLMEvalWaiver: %v", err)
	}

	// Second waiver attempt when eval_status is no longer failed must fail with pgx.ErrNoRows.
	err = db.UpdateLLMEvalWaiver(ctx, model.LLMRoleToolAgent, map[string]any{
		"status":       model.LLMEvalStatusWaived,
		"admin_reason": "stale waiver",
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("second UpdateLLMEvalWaiver err = %v, want pgx.ErrNoRows", err)
	}

	// Changing primary model preserves model_evals; clearing API key resets everything.
	apiBase := "http://llm.example/v1"
	nextPrimary := "primary-v2"
	if err := db.UpsertLLMSystemConfig(ctx, model.LLMRoleToolAgent, model.LLMSystemConfigUpdate{
		BackendType: model.LLMBackendLlamaServer,
		APIBase:     &apiBase,
		ModelName:   &nextPrimary,
		APIKeyState: model.LLMAPIKeyStateUnchanged,
		Enabled:     true,
	}, nil); err != nil {
		t.Fatalf("UpsertLLMSystemConfig model change: %v", err)
	}
	configs, err := db.GetLLMSystemConfig(ctx)
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	var cfg *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			cfg = &configs[i]
			break
		}
	}
	if cfg == nil {
		t.Fatal("tool_agent missing")
	}
	if items, ok := cfg.EvalReport["model_evals"].([]any); !ok || len(items) != 1 {
		t.Fatalf("expected model_evals preserved across primary model switch, got %#v", cfg.EvalReport)
	}

	if err := db.UpsertLLMSystemConfig(ctx, model.LLMRoleToolAgent, model.LLMSystemConfigUpdate{
		BackendType: model.LLMBackendLlamaServer,
		APIBase:     &apiBase,
		ModelName:   &nextPrimary,
		APIKeyState: model.LLMAPIKeyStateClear,
		Enabled:     true,
	}, nil); err != nil {
		t.Fatalf("UpsertLLMSystemConfig key clear: %v", err)
	}
	configs, _ = db.GetLLMSystemConfig(ctx)
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent && len(configs[i].EvalReport) != 0 {
			t.Fatalf("expected eval_report cleared after API key clear, got %#v", configs[i].EvalReport)
		}
	}
}

func readLLMRole(t *testing.T, db *DB, role string) model.LLMSystemConfig {
	t.Helper()
	c, _, err := db.GetLLMRole(t.Context(), role)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newLLMTestRole(t *testing.T, db *DB) string {
	t.Helper()
	role := "test-" + uuid.NewString()
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM llm_system_config WHERE role=$1`, role); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return role
}

func TestLLMRoleRevisionAndGuardedWrites(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	other := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	role := newLLMTestRole(t, db)
	base, primary, key := "https://llm.example/v1", "primary", "ciphertext"
	var zero int64
	update := model.LLMSystemConfigUpdate{BackendType: model.LLMBackendOpenAI, APIBase: &base, ModelName: &primary, Enabled: true, Revision: &zero}
	conflict := func(err error) {
		t.Helper()
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("expected revision conflict, got %v", err)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	conflict(db.UpsertLLMSystemConfig(ctx, role, update, nil))
	update.Revision = nil
	must(db.UpsertLLMSystemConfig(ctx, role, update, nil))
	cfg := readLLMRole(t, db, role)
	if cfg.Revision != 0 || cfg.ReasoningEffort != nil {
		t.Fatalf("initial revision=%d effort=%v", cfg.Revision, cfg.ReasoningEffort)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE llm_system_config SET reasoning_effort='other' WHERE role=$1`, role); err == nil {
		t.Fatal("invalid effort accepted")
	}
	update.APIKeyState = model.LLMAPIKeyStateSet
	update.Revision = &cfg.Revision
	must(other.UpsertLLMSystemConfig(ctx, role, update, &key))
	report := map[string]any{"status": model.LLMEvalStatusPassed}
	conflict(db.UpsertLLMSystemConfig(ctx, role, update, &key))
	conflict(db.SaveLLMEvaluation(ctx, role, model.LLMEvalStatusPassed, report, false, cfg.Revision, nil))
	conflict(db.SaveLLMEvaluation(ctx, role, model.LLMEvalStatusPassed, report, true, cfg.Revision, nil))
	conflict(db.DeleteLLMModelEvalResult(ctx, role, "alt", cfg.Revision))
	current, enc, err := db.GetLLMRole(ctx, role)
	must(err)
	if current.Revision != 1 || !current.HasAPIKey || enc != key || current.EvalStatus != model.LLMEvalStatusUntested {
		t.Fatal("snapshot or conflict handling inconsistent after key rotation")
	}

	// Simulate lease expiry while waiting for the role lock.
	expired := errors.New("lease expired")
	calls := 0
	guard := func(context.Context, pgx.Tx) error {
		calls++
		if calls == 2 {
			return expired
		}
		return nil
	}
	err = db.SaveLLMEvaluation(ctx, role, model.LLMEvalStatusPassed, report, false, 1, guard)
	if !errors.Is(err, expired) || calls != 2 || readLLMRole(t, db, role).Revision != 1 {
		t.Fatalf("guard calls=%d err=%v, expected rollback", calls, err)
	}
	must(db.SaveLLMEvaluation(ctx, role, model.LLMEvalStatusFailed, map[string]any{"status": "failed"}, false, 1, nil))
	waiver := map[string]any{"status": "waived", "admin_reason": "reviewed"}
	conflict(db.UpdateLLMEvalWaiver(ctx, role, waiver, 1))
	must(db.UpdateLLMEvalWaiver(ctx, role, waiver, 2))
	conflict(db.DeleteLLMModelEvalResult(ctx, role, "alt", 2))
	must(db.DeleteLLMModelEvalResult(ctx, role, "alt", 3))
	if after := readLLMRole(t, db, role); after.Revision != 4 || after.EvalStatus != model.LLMEvalStatusWaived {
		t.Fatalf("unexpected state after waiver and deletion: %+v", after)
	}
	// A direct update by a legacy client must also advance the revision.
	_, err = db.Pool.Exec(ctx, `UPDATE llm_system_config SET revision=0 WHERE role=$1`, role)
	must(err)
	if after := readLLMRole(t, db, role); after.Revision != 5 {
		t.Fatalf("trigger allowed revision reset to %d", after.Revision)
	}
}

func TestLLMRoleOriginAndEffortChanges(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	role := newLLMTestRole(t, db)
	base, primary, key, effort := "https://llm.example/v1", "primary", "encrypted", "high"
	update := model.LLMSystemConfigUpdate{BackendType: model.LLMBackendOpenAI, APIBase: &base, ModelName: &primary, Enabled: true, APIKeyState: model.LLMAPIKeyStateSet, ReasoningEffort: model.OptionalValue(effort)}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.UpsertLLMSystemConfig(ctx, role, update, &key))
	update.APIKeyState = model.LLMAPIKeyStateUnchanged
	update.ReasoningEffort = model.Optional[string]{}
	base = "https://LLM.EXAMPLE:443/"
	must(db.UpsertLLMSystemConfig(ctx, role, update, nil))
	if got := readLLMRole(t, db, role).EffectiveReasoningEffort(); got != effort {
		t.Fatalf("omitted effort became %q", got)
	}
	for _, different := range []string{"http://llm.example/v1", "https://llm.example:8443/v1", "https://llm.example/sub/v1", "https://other.example/v1"} {
		base = different
		if err := db.UpsertLLMSystemConfig(ctx, role, update, nil); !errors.Is(err, ErrLLMKeyOriginChanged) {
			t.Errorf("unchanged key on %s: %v", different, err)
		}
	}
	base = "https://llm.example/v1"
	update.APIKeyState = model.LLMAPIKeyStateClear
	must(db.UpsertLLMSystemConfig(ctx, role, update, nil))
	update.APIKeyState = model.LLMAPIKeyStateUnchanged
	seed := func() {
		_, err := db.Pool.Exec(ctx, `UPDATE llm_system_config SET eval_status='passed',
			eval_report='{"model_evals":[{"status":"passed","model_name":"alt"}]}' WHERE role=$1`, role)
		must(err)
	}
	checkReset := func(wantEffort string) {
		t.Helper()
		must(db.UpsertLLMSystemConfig(ctx, role, update, nil))
		cfg := readLLMRole(t, db, role)
		if cfg.EvalStatus != model.LLMEvalStatusUntested || len(cfg.EvalReport) > 0 || cfg.EffectiveReasoningEffort() != wantEffort {
			t.Fatalf("identity changed but configuration not reset as expected: %+v", cfg)
		}
	}
	seed()
	base = "http://llm.example/v1"
	checkReset(effort)
	seed()
	update.ReasoningEffort = model.OptionalNull[string]()
	checkReset("")
	update.ReasoningEffort = model.OptionalValue(effort)
	must(db.UpsertLLMSystemConfig(ctx, role, update, nil))
	seed()
	update.ReasoningEffort = model.Optional[string]{}
	update.BackendType = model.LLMBackendOllama
	checkReset("")
}

func TestLLMAlternativeFailureReplacesEquivalentLegacyApprovals(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	role := newLLMTestRole(t, db)
	base, primary := "https://llm.example/v1", "primary"
	if err := db.UpsertLLMSystemConfig(ctx, role, model.LLMSystemConfigUpdate{BackendType: model.LLMBackendOpenAI, APIBase: &base, ModelName: &primary, Enabled: true}, nil); err != nil {
		t.Fatal(err)
	}
	cfg := readLLMRole(t, db, role)
	legacy, _ := cfg.CurrentEvalIdentity()
	legacy.ModelName = "alt"
	current := legacy
	current.ContextWindow = 8000
	other := current
	other.ReasoningEffort = "low"
	differentWindow := current
	differentWindow.ContextWindow = 16000
	var items []any
	for _, id := range []model.LLMEvalIdentity{legacy, current, other, differentWindow, legacy} {
		items = append(items, map[string]any{"status": "passed", "identity": id})
	}
	_, err := db.Pool.Exec(ctx, `UPDATE llm_system_config SET eval_status='waived',eval_report=$2::jsonb WHERE role=$1`, role, map[string]any{"admin_reason": "reviewed", "model_evals": items})
	if err != nil {
		t.Fatal(err)
	}
	cfg = readLLMRole(t, db, role)
	if !cfg.AllowsModelOverrideWithFallback("alt", 8000) {
		t.Fatal("missing initial approval")
	}
	err = db.SaveLLMEvaluation(ctx, role, model.LLMEvalStatusFailed, map[string]any{"status": "failed", "identity": current}, true, cfg.Revision, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg = readLLMRole(t, db, role)
	items, _ = cfg.EvalReport["model_evals"].([]any)
	if len(items) != 3 || cfg.AllowsModelOverrideWithFallback("alt", 8000) || len(cfg.ApprovedOverrideModelsWithFallback(8000)) != 0 || !cfg.AllowsModelOverrideWithFallback("alt", 16000) || cfg.EvalStatus != model.LLMEvalStatusWaived || !cfg.HasAdminWaiverReason() {
		t.Fatalf("unexpected alternate replacement: %+v", cfg)
	}
}

func TestLLMConcurrentInsertCannotInheritCredential(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	other := &DB{Pool: testdb.Open(t)}
	role := newLLMTestRole(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	const original = "https://first.example/v1"
	_, err = tx.Exec(ctx, `INSERT INTO llm_system_config (role, backend_type, api_base, api_key_enc)
		VALUES ($1,'openai',$2,'encrypted')`, role, original)
	if err != nil {
		t.Fatal(err)
	}

	// The conflicting row is still invisible to SELECT FOR UPDATE. Wait
	// until the other connection has reached its unique-key check.
	done := make(chan error, 1)
	go func() {
		done <- other.UpsertLLMSystemConfig(ctx, role, model.LLMSystemConfigUpdate{
			BackendType: model.LLMBackendOpenAI, APIBase: new("https://second.example/v1"),
			APIKeyState: model.LLMAPIKeyStateUnchanged,
		}, nil)
	}()
	for {
		var waiting bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM pg_locks waiter JOIN pg_locks holder USING (transactionid)
			WHERE holder.pid = pg_backend_pid() AND holder.granted AND NOT waiter.granted
		)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("write did not wait for concurrent insert: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("concurrent insert returned %v, want conflict", err)
	}
	cfg, enc, err := db.GetLLMRole(ctx, role)
	if err != nil || cfg.APIBase == nil || *cfg.APIBase != original || enc != "encrypted" || cfg.Revision != 0 {
		t.Fatalf("concurrent insert replaced destination or credential: %v", err)
	}
}

func TestLLMInsertRestoresBuiltInCapabilities(t *testing.T) {
	// Shadow the seeded roles on one connection without changing shared rows.
	ctx := t.Context()
	pcfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	pcfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE TEMP TABLE llm_system_config (LIKE public.llm_system_config INCLUDING ALL)`); err != nil {
		t.Fatal(err)
	}
	db := &DB{Pool: pool}
	for role, want := range map[string][]string{
		model.LLMRoleToolAgent:       {"streaming_chat", "tool_calls", "json_args", "german_answers", "sql_readonly", "write_preview"},
		model.LLMRoleDocumentExtract: {"document_extract", "json_extract", "long_context"},
		model.LLMRoleMarkdownExtract: {"markdown_extract", "table_preservation"},
		model.LLMRoleVision:          {"vision"},
	} {
		update := model.LLMSystemConfigUpdate{BackendType: model.LLMBackendDisabled}
		if err := db.UpsertLLMSystemConfig(ctx, role, update, nil); err != nil {
			t.Fatal(err)
		}
		if got := readLLMRole(t, db, role).CapabilityFlags; !slices.Equal(got, want) {
			t.Errorf("%s capabilities = %v, want %v", role, got, want)
		}
	}
}

func TestLLMPrimaryFailureRevokesPriorAlternateApproval(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	role := newLLMTestRole(t, db)
	setPrimary := func(name string) model.LLMSystemConfig {
		t.Helper()
		update := model.LLMSystemConfigUpdate{BackendType: model.LLMBackendOpenAI, APIBase: new("https://llm.example/v1"), ModelName: &name, Enabled: true}
		if err := db.UpsertLLMSystemConfig(ctx, role, update, nil); err != nil {
			t.Fatal(err)
		}
		return readLLMRole(t, db, role)
	}
	cfg := setPrimary("primary")
	legacy, _ := cfg.CurrentEvalIdentity()
	legacy.ModelName = "candidate"
	current := legacy
	current.ContextWindow = 8000
	otherWindow, otherEffort, otherSuite, otherModel := current, current, current, current
	otherWindow.ContextWindow = 16000
	otherEffort.ReasoningEffort = "low"
	otherSuite.SuiteHash = "previous-suite"
	otherModel.ModelName = "other"
	var items []any
	for _, id := range []model.LLMEvalIdentity{legacy, current, otherWindow, otherEffort, otherSuite, otherModel} {
		items = append(items, map[string]any{"status": "passed", "identity": id})
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE llm_system_config SET eval_report=$2::jsonb WHERE role=$1`, role, map[string]any{"model_evals": items}); err != nil {
		t.Fatal(err)
	}
	if !readLLMRole(t, db, role).AllowsModelOverrideWithFallback("candidate", 8000) {
		t.Fatal("candidate not initially approved")
	}
	cfg = setPrimary("candidate")
	report := map[string]any{"status": "failed", "identity": current}
	if err := db.SaveLLMEvaluation(ctx, role, model.LLMEvalStatusFailed, report, false, cfg.Revision, nil); err != nil {
		t.Fatal(err)
	}
	cfg = setPrimary("primary")
	items, _ = cfg.EvalReport["model_evals"].([]any)
	if len(items) != 4 || cfg.AllowsModelOverrideWithFallback("candidate", 8000) || !cfg.AllowsModelOverrideWithFallback("candidate", 16000) || !cfg.AllowsModelOverrideWithFallback("other", 8000) {
		t.Fatalf("incorrect alternate approvals after primary failure: %v", items)
	}
}
