package agent

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

func TestModelFacingSchemaDropsOnlyLargeBounds(t *testing.T) {
	in := json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","items":{"type":"string","maxLength":40},"minItems":1,"maxItems":5000},"geometry":{"type":"string","maxLength":500000},"name":{"type":"string","maxLength":1000}}}`)
	var got map[string]any
	if err := json.Unmarshal(modelFacingSchema(in), &got); err != nil {
		t.Fatalf("result does not parse: %v", err)
	}
	props := got["properties"].(map[string]any)
	ids := props["ids"].(map[string]any)
	if _, ok := ids["maxItems"]; ok {
		t.Fatalf("maxItems 5000 kept: %v", ids)
	}
	if ids["minItems"] != float64(1) || ids["items"].(map[string]any)["maxLength"] != float64(40) {
		t.Fatalf("small bounds changed: %v", ids)
	}
	if _, ok := props["geometry"].(map[string]any)["maxLength"]; ok {
		t.Fatal("maxLength 500000 kept")
	}
	if props["name"].(map[string]any)["maxLength"] != float64(1000) {
		t.Fatal("bound at the limit was dropped")
	}
}

func TestModelFacingSchemaKeepsUnchangedSchemasByteIdentical(t *testing.T) {
	for _, raw := range []string{
		`{"type":"object","properties":{"limit":{"type":"integer","maximum":5000}}}`,
		`{"type": "object",  "properties": {}}`,
		`not json`,
		``,
	} {
		if got := string(modelFacingSchema(json.RawMessage(raw))); got != raw {
			t.Fatalf("schema %q changed to %q", raw, got)
		}
	}
}

func TestWithModelFacingSchemasLeavesTheRegistryCatalogUntouched(t *testing.T) {
	original := json.RawMessage(`{"type":"array","maxItems":5000}`)
	catalog := ToolCatalog{Visible: []ToolInfo{{Name: "bulk", Definition: llmwire.ToolDefinition{Name: "bulk", InputSchema: original}}}}
	out := withModelFacingSchemas(catalog)
	if string(out.Visible[0].Definition.InputSchema) != `{"type":"array"}` {
		t.Fatalf("model schema = %s", out.Visible[0].Definition.InputSchema)
	}
	if string(catalog.Visible[0].Definition.InputSchema) != string(original) {
		t.Fatalf("registry catalog changed: %s", catalog.Visible[0].Definition.InputSchema)
	}
}
