package auth

import (
	"encoding/json"
	"strings"
	"testing"
)

// The export contains the messages with their tool data, but no key of a
// place or a route preview, wherever it stands in that data.
func TestDataExportLeavesOutRouteKeys(t *testing.T) {
	const id = "0f8b1c2d-3e4f-4a5b-8c6d-7e8f9a0b1c2d"
	pool := openGearExportDB(t)
	userID := createUserForGearTest(t, pool)
	result, _ := json.Marshal(map[string]any{"distance_m": 1200, "route_preview_token": id})
	calls, _ := json.Marshal([]map[string]any{{
		"tool": "plan_route_between", "args": map[string]any{"from": map[string]any{"ref": "route-ref:" + id}},
		"model_args": map[string]any{"from": map[string]any{"ref": "route-ref:" + id}}, "model_result": string(result),
	}})
	if _, err := pool.Exec(t.Context(), `
		WITH chat AS (INSERT INTO chat_sessions (user_id, title) VALUES ($1, 'Synthetic chat') RETURNING id)
		INSERT INTO chat_messages (session_id, role, content, tool_calls, metadata)
		SELECT id, 'assistant', 'Synthetic answer', $2::jsonb, '{"params":{"preview_token":"`+id+`"}}' FROM chat`, userID, string(calls)); err != nil {
		t.Fatal(err)
	}
	rows := readZIPEntry(t, runExportForUser(t, pool, userID), "data/chat_messages.json")
	if len(rows) != 1 {
		t.Fatalf("messages = %v", rows)
	}
	raw, _ := json.Marshal(rows[0])
	if got := string(raw); strings.Contains(got, id) {
		t.Errorf("export contains a key: %s", got)
	} else if !strings.Contains(got, "Synthetic answer") || !strings.Contains(got, "plan_route_between") || !strings.Contains(got, "1200") {
		t.Errorf("export lost other content: %s", got)
	}
}
