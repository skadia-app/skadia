package rules

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCollectSensitiveActions(t *testing.T) {
	rule := model.AutomationRule{
		Actions: json.RawMessage(`[
 {"action":"set_field","params":{"field":"is_commute","value":true}},
 {"action":"set_field","params":{"field":"hide_map","value":false}},
 {"action":"set_visibility"},
 {"action":"webhook","params":{"url":"https://name:private@receiver.example:9443/a%2Fb?secret=1#fragment"}}
 ]`),
		Branches: json.RawMessage(`[
 {"actions":[{"action":"remove_tag"},{"action":"run_task"}]},
 {"actions":[{"action":"set_field","params":{"field":"exclude_from_stats"}},{"action":"set_exclude_from_heatmap"}]}
 ]`)}
	want := []SensitiveActionInfo{
		{Action: "set_field", Field: "hide_map", Path: "actions[1]"},
		{Action: "set_visibility", Path: "actions[2]"},
		{Action: "webhook", URL: "https://receiver.example:9443/a%2Fb", Redacted: true, Path: "actions[3]"},
		{Action: "remove_tag", Path: "branches[0].actions[0]"},
		{Action: "run_task", Path: "branches[0].actions[1]"},
		{Action: "set_field", Field: "exclude_from_stats", Path: "branches[1].actions[0]"},
		{Action: "set_field", Field: "exclude_from_heatmap", Path: "branches[1].actions[1]"},
	}
	if got := CollectSensitiveActions(rule); !reflect.DeepEqual(got, want) {
		t.Fatalf("sensitive actions = %+v, want %+v", got, want)
	}
	if got := CollectSensitiveActions(model.AutomationRule{}); got == nil || len(got) != 0 {
		t.Fatalf("empty rule: %+v", got)
	}
	if got, hidden := PreviewWebhookURL("https://invalid%xx/path?secret=1"); got != "" || !hidden {
		t.Fatalf("invalid destination exposed: %q", got)
	}
	if got, hidden := PreviewWebhookURL("https://receiver.example/path"); got != "https://receiver.example/path" || hidden {
		t.Fatalf("public destination: %q, hidden=%v", got, hidden)
	}
}
