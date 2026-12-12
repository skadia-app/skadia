package eval

import "testing"

func TestJSONOutputEnvelope(t *testing.T) {
	tc := Case{Expectations: Expectations{RequireJSONOutput: true}}
	for _, input := range []string{"{}", " [] ", "```\n{}\n```", "  ```  JsOn \t\r\n[{}]\r\n \t``` \r\n", "```json\n{\"a\":\"```\"}\n```"} {
		if got := validateCase(tc, Transcript{Content: input}); !got.Passed {
			t.Errorf("%q: %v", input, got.Failures)
		}
	}
	for _, input := range []string{"", "null", "true", "3", "\"str\"", "[] {}", "```json\nnull\n```", "```json\n{}{}\n```", "```json\n{bad}\n```", "before\n```\n{}\n```", "```\n{}\n```\nafter", "```js\n{}\n```", "```json {}\n```", "```\n{}```", "```\n{}\n```\n```\n{}\n```", "```\n```\n{}\n```\n```"} {
		if got := validateCase(tc, Transcript{Content: input}); got.Passed {
			t.Errorf("accepted %q", input)
		}
	}
	tc.Expectations.MinContentChars = 3
	if validateCase(tc, Transcript{Content: "```json\n{}\n```"}).Passed {
		t.Fatal("counted fence towards minimum length")
	}
}
func TestJSONEnvelopePreservesCaseRules(t *testing.T) {
	tested := 0
	for _, tc := range DefaultCases() {
		var prefix string
		switch tc.ID {
		case "document_invoice_json_extract":
			prefix = `{"invoice_date":"","vendor":"","currency":"","total_amount":"`
		case "vision_observation_json":
			prefix = `{"visible_objects":[],"uncertainty":"`
		default:
			continue
		}
		tested++
		for _, value := range []string{"ok", "```"} {
			want := value == "ok" || tc.Category == CategoryVision
			obj := prefix + value + `"}`
			for _, input := range []string{obj, "```json\n" + obj + "\n```"} {
				if got := validateCase(tc, Transcript{Content: input}); got.Passed != want {
					t.Errorf("%s %q: %v", tc.ID, input, got)
				}
			}
		}
	}
	if tested != 2 {
		t.Fatalf("checked %d cases", tested)
	}
}
