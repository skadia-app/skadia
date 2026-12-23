package database

import (
	"bytes"
	"encoding/json"
	"strings"
)

// visitGearRefs calls visit for every gear reference anywhere in a decoded
// rule list: holder[key] is the value of a gear condition ("field":
// "gear_id") with its operator, or the gear of a set_gear action, which
// counts as "eq".
func visitGearRefs(v any, visit func(holder map[string]any, key, op string)) {
	switch node := v.(type) {
	case map[string]any:
		if node["field"] == "gear_id" {
			op, _ := node["op"].(string)
			visit(node, "value", op)
		}
		if params, ok := node["params"].(map[string]any); ok && node["action"] == "set_gear" {
			visit(params, "gear_id", "eq")
		}
		for _, child := range node {
			visitGearRefs(child, visit)
		}
	case []any:
		for _, child := range node {
			visitGearRefs(child, visit)
		}
	}
}

// gearIDsOf returns the lower-cased ids of a single id or a list of ids.
func gearIDsOf(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{strings.ToLower(strings.TrimSpace(v))}
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, strings.ToLower(strings.TrimSpace(s)))
			}
		}
		return out
	}
	return nil
}

// decodeRuleJSON decodes a stored rule list keeping numbers as written;
// empty and null lists decode to nil.
func decodeRuleJSON(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}
