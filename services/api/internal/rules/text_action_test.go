package rules

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTextActionContract(t *testing.T) {
	for _, tc := range []struct {
		action, text, key string
		value             any
		valid             bool
	}{
		{"prepend_title", strings.Repeat("ö", 200), "overwrite_manual", true, true},
		{"append_title", strings.Repeat("ö", 201), "", nil, false},
		{"prepend_title", "{ title |Default}", "", nil, false},
		{"append_title", "{title}", "", nil, false},
		{"prepend_title", "X", "overwrite_manual", 1, false},
		{"append_title", "X", "overwrite_manual", nil, false},
		{"set_description", "  ", "", nil, false},
		{"set_description", "{title}", "", nil, true},
		{"set_description", "Text", "only_if_empty", "false", false},
		{"set_description", strings.Repeat("a", 2000), "only_if_empty", false, true},
		{"set_description", strings.Repeat("a", 2001), "", nil, false},
	} {
		params := map[string]any{"template": tc.text}
		if tc.key != "" {
			params[tc.key] = tc.value
		}
		raw, _ := json.Marshal(params)
		actions := []Action{{Action: tc.action, Params: raw}}
		body, _ := json.Marshal(actions)
		if err := ValidateRuleActionParamsJSON(body, nil); (err == nil) != tc.valid {
			t.Errorf("%s %s=%v: %v", tc.action, tc.key, tc.value, err)
		}
		if tc.valid {
			changes := Apply(actions)
			if len(changes) != 1 || changes[0].Field != tc.action {
				t.Fatal(changes)
			}
			edit := changes[0].Value.(TextEdit)
			if edit.Text != tc.text || edit.OverwriteManual != (tc.value == true) || edit.OnlyIfEmpty != (tc.value != false) {
				t.Fatal(edit)
			}
		}
	}
}
