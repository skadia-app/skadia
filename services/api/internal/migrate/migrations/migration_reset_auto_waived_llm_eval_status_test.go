package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMigration_ResetAutoWaivedLLMEvalStatus(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx)

	// Seed 3 distinct rows: synthetic auto-waived (with model_evals that must be
	// preserved), genuine manual waiver, and passed.
	_, err = tx.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES
			('tool_agent', 'llama_server', 'http://host.containers.internal:8000/v1', 'm1', true, 'waived', '{"admin_reason":"Admin configured direct LLM backend","status":"waived","model_evals":[{"model_name":"override-m","status":"passed"}]}'::jsonb),
			('vision', 'llama_server', 'http://host.containers.internal:8000/v1', 'm1', true, 'waived', '{"admin_reason":"Manually reviewed OCR output","status":"waived"}'::jsonb),
			('document_extract', 'llama_server', 'http://host.containers.internal:8000/v1', 'm1', true, 'passed', '{"status":"passed"}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`)
	if err != nil {
		t.Fatalf("seed llm_system_config: %v", err)
	}

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	sqlBytes, err := os.ReadFile(filepath.Join(filepath.Dir(file), "000410_reset_auto_waived_llm_eval_status.up.sql"))
	if err != nil {
		t.Fatalf("read migration up sql: %v", err)
	}
	if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
		t.Fatalf("exec migration up sql: %v", err)
	}

	checkStatus := func(role, want string) {
		t.Helper()
		var got string
		if err := tx.QueryRow(ctx, `SELECT eval_status FROM llm_system_config WHERE role = $1`, role).Scan(&got); err != nil {
			t.Fatalf("query %s: %v", role, err)
		}
		if got != want {
			t.Fatalf("role %s eval_status = %q, want %q", role, got, want)
		}
	}

	checkStatus("tool_agent", "untested")
	checkStatus("vision", "waived")
	checkStatus("document_extract", "passed")

	var preservedCount int
	var hasAdminReason bool
	if err := tx.QueryRow(ctx, `
		SELECT jsonb_array_length(COALESCE(eval_report->'model_evals', '[]'::jsonb)),
		       (eval_report ? 'admin_reason')
		FROM llm_system_config
		WHERE role = 'tool_agent'
	`).Scan(&preservedCount, &hasAdminReason); err != nil {
		t.Fatalf("query tool_agent eval_report: %v", err)
	}
	if preservedCount != 1 || hasAdminReason {
		t.Fatalf("tool_agent eval_report model_evals=%d hasAdminReason=%v, want 1 and false", preservedCount, hasAdminReason)
	}
}
