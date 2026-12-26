package rules

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SensitiveActionInfo describes one action in a normalized rule without
// exposing private webhook parameters to the confirmation UI.
type SensitiveActionInfo struct {
	Action   string `json:"action"`
	Field    string `json:"field,omitempty"`
	URL      string `json:"url,omitempty"`
	Redacted bool   `json:"redacted,omitempty"`
	Path     string `json:"path"`
}

// PreviewWebhookURL returns only the destination visible in a confirmation.
// Older rules may have URLs that would no longer pass validation.
func PreviewWebhookURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", true
	}
	hidden := u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != ""
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), hidden
}

// CollectSensitiveActions visits every possible action, including branches
// that might not match an activity during a trial run.
func CollectSensitiveActions(rule model.AutomationRule) []SensitiveActionInfo {
	out := []SensitiveActionInfo{}
	flat, branches, err := decodeActionLists(rule.Actions, rule.Branches)
	if err != nil {
		// An unreadable legacy action list must never allow automatic execution.
		return []SensitiveActionInfo{{Action: "unknown", Path: "actions"}}
	}
	collect := func(actions []ruleActionMap, prefix string) {
		for i, a := range actions {
			name, _ := a["action"].(string)
			params, _ := a["params"].(map[string]any)
			info := SensitiveActionInfo{Action: name, Path: fmt.Sprintf("%sactions[%d]", prefix, i)}
			switch name {
			case "webhook":
				raw, _ := params["url"].(string)
				info.URL, info.Redacted = PreviewWebhookURL(raw)
			case "set_visibility", "remove_tag", "run_task", "set_counting":
			case "set_field":
				info.Field, _ = params["field"].(string)
				switch info.Field {
				case "exclude_from_heatmap", "exclude_from_stats", "hide_map":
				default:
					continue
				}
			case "set_exclude_from_heatmap", "set_exclude_from_stats", "set_hide_map":
				info.Action, info.Field = "set_field", strings.TrimPrefix(name, "set_")
			default:
				continue
			}
			out = append(out, info)
		}
	}
	collect(flat, "")
	for i, actions := range branches {
		collect(actions, fmt.Sprintf("branches[%d].", i))
	}
	return out
}
