package agent

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

var workshopReads = []string{"workshop_parts", "workshop_mounts", "workshop_costs", "workshop_places"}

func IsWorkshopRead(name string) bool { return slices.Contains(workshopReads, name) }

// A stored overview may come from a different model or a wider grant.
// Check the names even in a legacy summary, before fitting the replay.
func replayWorkshopManifest(call HistoryToolCall, allowed func(string, json.RawMessage) bool) bool {
	if call.Tool != "get_agent_capability_manifest" {
		return true
	}
	text := marshalReplay(decodeResult(call.Result))
	for _, name := range workshopReads {
		if strings.Contains(text, name) && !allowed(name, nil) {
			return false
		}
	}
	return true
}

// FitWorkshopPage applies the same whole-entry cut to the external response
// as the chat projection does. The wire result has no projection envelope.
func FitWorkshopPage(raw string, budget int) (string, bool) {
	data, ok := decodeResult(raw).(map[string]any)
	if !ok {
		return "", false
	}
	data["details_limited"] = true
	var result string
	ok = fitResultPage(data, "entries", func(page any) bool {
		result = marshalReplay(page)
		return utf8.RuneCountInString(result) <= budget
	})
	return result, ok
}
