package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWithoutRouteKeys(t *testing.T) {
	const id = "0f8b1c2d-3e4f-4a5b-8c6d-7e8f9a0b1c2d"
	inner, _ := json.Marshal(map[string]any{"route_preview_token": id, "candidates": []any{map[string]any{"ref": RouteRefPrefix + id, "name": "Synthetic Pass"}}})
	nested, _ := json.Marshal(map[string]any{"model_result": string(inner), "preview_token": id})
	twice, _ := json.Marshal([]string{string(nested)})
	for name, raw := range map[string]string{
		"plain": string(inner), "text in JSON": string(nested), "text in text": string(twice),
		"spaced": `{"from": {"ref": "route-ref:` + id + `"}, "preview_token" : "` + id + `"}`,
	} {
		got := WithoutRouteKeys(json.RawMessage(raw))
		if strings.Contains(string(got), id) || !json.Valid(got) {
			t.Errorf("%s: %s", name, got)
		}
		if strings.Contains(raw, "Synthetic Pass") != strings.Contains(string(got), "Synthetic Pass") {
			t.Errorf("%s lost other content: %s", name, got)
		}
		if again := WithoutRouteKeys(got); string(again) != string(got) {
			t.Errorf("%s: second pass changed %s to %s", name, got, again)
		}
	}
	// A text cut off inside a key keeps no part of it.
	for _, raw := range []string{string(nested), string(twice)} {
		for end := range len(raw) {
			got := WithoutRouteKeys(raw[:end])
			if strings.Contains(got, id[:4]) {
				t.Fatalf("cut at %d: %s", end, got)
			}
		}
	}
	const other = `{"token":"kept","preview":{"distance_m":1200},"id":"` + id + `","note":"route-ref: none"}`
	if got := WithoutRouteKeys(other); got != other {
		t.Errorf("unrelated data changed: %s", got)
	}
}
