package eval

import (
	"context"
	"encoding/json"
	"testing"
)

// TestOfferedSchemasHaveNoLargeRepetitionBounds checks the requests sent to
// the model: no tool schema shows an item or length bound above 1000, also
// for tools whose registry schema has one (search_pois_on_route).
func TestOfferedSchemasHaveNoLargeRepetitionBounds(t *testing.T) {
	scenario := conversationScenario{
		ID: "schema-bounds",
		Turns: []conversationTurn{{
			Messages: map[string]string{"de": "Welche Orte liegen an meiner Route?"},
		}},
	}
	outcome := runScenario(context.Background(), replayRun(t, "large", scenario), scenario, "de")
	if len(outcome.Turns) != 1 || len(outcome.Turns[0].Requests) == 0 {
		t.Fatalf("no model request recorded: %+v", outcome.Turns)
	}
	sawRouteTool := false
	for idx, req := range outcome.Turns[0].Requests {
		var body struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"input_schema"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(req.body), &body); err != nil {
			t.Fatalf("request %d body: %v", idx, err)
		}
		for _, tool := range body.Tools {
			if tool.Name == "search_pois_on_route" {
				sawRouteTool = true
			}
			var schema any
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatalf("request %d tool %s schema: %v", idx, tool.Name, err)
			}
			if key, n, ok := largeBound(schema); ok {
				t.Fatalf("request %d tool %s shows %s=%v to the model", idx, tool.Name, key, n)
			}
		}
	}
	if !sawRouteTool {
		t.Fatal("fixture: search_pois_on_route was not offered, the test checks nothing")
	}
}

func largeBound(node any) (string, float64, bool) {
	switch v := node.(type) {
	case map[string]any:
		for _, key := range []string{"maxItems", "minItems", "maxLength", "minLength"} {
			if n, ok := v[key].(float64); ok && n > 1000 {
				return key, n, true
			}
		}
		for _, child := range v {
			if key, n, ok := largeBound(child); ok {
				return key, n, true
			}
		}
	case []any:
		for _, child := range v {
			if key, n, ok := largeBound(child); ok {
				return key, n, true
			}
		}
	}
	return "", 0, false
}
