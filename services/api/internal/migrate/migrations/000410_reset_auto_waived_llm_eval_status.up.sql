-- Reset legacy auto-waived LLM role rows created when saving an active role
-- automatically wrote eval_status='waived'. Genuine manual waivers with custom
-- admin reasons and passed/failed eval records are left untouched.
UPDATE llm_system_config
SET eval_status = 'untested',
    eval_report = jsonb_strip_nulls(jsonb_build_object('model_evals', eval_report->'model_evals')),
    updated_at = NOW()
WHERE eval_status = 'waived'
  AND eval_report->>'admin_reason' = 'Admin configured direct LLM backend';
