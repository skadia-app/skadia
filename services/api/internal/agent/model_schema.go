package agent

import (
	"encoding/json"
)

// modelSchemaMaxRepetition is the largest item or length bound a tool schema
// shows the model. Larger bounds only protect the backend, which validates
// every call against the full schema, while decoders that turn the schema
// into a grammar reject them and fail the whole request.
const modelSchemaMaxRepetition = 1000

// repetitionBounds are the schema keywords that become repetition counts in
// a grammar.
var repetitionBounds = []string{"maxItems", "minItems", "maxLength", "minLength"}

// withModelFacingSchemas returns the catalog with the tool definitions as the
// model sees them: bounds above modelSchemaMaxRepetition are left out.
func withModelFacingSchemas(catalog ToolCatalog) ToolCatalog {
	if len(catalog.Visible) == 0 {
		return catalog
	}
	visible := make([]ToolInfo, len(catalog.Visible))
	copy(visible, catalog.Visible)
	for i := range visible {
		visible[i].Definition.InputSchema = modelFacingSchema(visible[i].Definition.InputSchema)
	}
	catalog.Visible = visible
	return catalog
}

// modelFacingSchema drops repetition bounds above modelSchemaMaxRepetition.
// A schema without such bounds, or one that does not parse, is returned
// unchanged byte for byte.
func modelFacingSchema(schema json.RawMessage) json.RawMessage {
	if len(schema) == 0 {
		return schema
	}
	var doc any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return schema
	}
	if !dropLargeRepetitionBounds(doc) {
		return schema
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return schema
	}
	return out
}

func dropLargeRepetitionBounds(node any) bool {
	changed := false
	switch v := node.(type) {
	case map[string]any:
		for _, key := range repetitionBounds {
			if n, ok := v[key].(float64); ok && n > modelSchemaMaxRepetition {
				delete(v, key)
				changed = true
			}
		}
		for _, child := range v {
			if dropLargeRepetitionBounds(child) {
				changed = true
			}
		}
	case []any:
		for _, child := range v {
			if dropLargeRepetitionBounds(child) {
				changed = true
			}
		}
	}
	return changed
}
