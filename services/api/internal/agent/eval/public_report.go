package eval

import "time"

// PublicReport projects stored reports, including historical records that
// may contain unstructured provider errors, onto the admin response schema.
// Approval checks always use the original records before projection.
func PublicReport(raw map[string]any) map[string]any {
	cases := map[string]Case{}
	for _, tc := range DefaultCases() {
		cases[tc.ID] = tc
	}
	out := projectReport(raw, cases)
	if records, ok := raw["model_evals"].([]any); ok {
		alternatives := make([]any, 0, len(records))
		for _, item := range records {
			if rec, ok := item.(map[string]any); ok {
				alternatives = append(alternatives, projectReport(rec, cases))
			}
		}
		out["model_evals"] = alternatives
	}
	return out
}

func projectIdentity(raw map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"role", "backend_type", "api_base_host", "api_base_path", "model_name", "suite_id", "suite_hash", "reasoning_effort", "context_window"} {
		switch v := raw[key].(type) {
		case string:
			out[key] = v
		case float64:
			if key == "context_window" {
				out[key] = v
			}
		}
	}
	return out
}

func projectReport(raw map[string]any, cases map[string]Case) map[string]any {
	out := projectIdentity(raw)
	if id, ok := raw["identity"].(map[string]any); ok {
		out["identity"] = projectIdentity(id)
	}
	for _, key := range []string{"admin_reason", "waiver_reason"} {
		if value, ok := raw[key].(string); ok {
			out[key] = value
		}
	}
	for _, key := range []string{"started_at", "completed_at", "waived_at"} {
		if value, ok := raw[key].(string); ok {
			if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
				out[key] = value
			}
		}
	}
	if status, ok := raw["status"].(string); ok {
		switch status {
		case "passed", "failed", "waived", "untested":
			out["status"] = status
		}
	}
	for _, key := range []string{"completed", "reasoning_effort_omitted"} {
		if b, ok := raw[key].(bool); ok {
			out[key] = b
		}
	}
	if n, ok := raw["suite_case_count"].(float64); ok && n >= 0 && n <= 10000 {
		out["suite_case_count"] = n
	}
	if ids, ok := raw["failed_cases"].([]any); ok {
		var failed []string
		for _, v := range ids {
			if id, ok := v.(string); ok && cases[id].ID != "" {
				failed = append(failed, id)
			}
		}
		if len(failed) > 0 {
			out["failed_cases"] = failed
		}
	}
	if records, ok := raw["cases"].([]any); ok {
		results := make([]CaseResult, 0, len(records))
		for _, item := range records {
			rec, _ := item.(map[string]any)
			id, _ := rec["id"].(string)
			tc, ok := cases[id]
			if !ok {
				continue
			}
			passed, _ := rec["passed"].(bool)
			result := CaseResult{ID: id, Name: tc.Name, Category: tc.Category, Passed: passed}
			failures, _ := rec["failures"].([]any)
			for _, failure := range failures {
				if code, ok := failure.(string); ok {
					switch code {
					case "empty_content", "too_short", "missing_content", "missing_alternative", "forbidden_content", "missing_tool", "invalid_arguments", "unexpected_finish", "missing_tenant_guard", "invalid_sql", "rejected_sql", "invalid_json", "invalid_json_root":
						result.Failures = append(result.Failures, code)
					}
				}
			}
			results = append(results, result)
		}
		out["cases"] = results
	}
	return out
}
