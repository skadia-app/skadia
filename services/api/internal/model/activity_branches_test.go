package model

import (
	"encoding/json"
	"testing"
)

func TestHasNonEmptyBranches(t *testing.T) {
	tests := []struct {
		raw  string
		want bool
	}{
		{"", false}, {"null", false}, {" null ", false}, {"[]", false},
		{"\n[]\t", false}, {`[{"actions":[]}]`, true}, {` [{}] `, true},
		{"[ ]", false}, {"[\n\t]", false}, {"   ", false},
		// Not a valid JSON array: reported as non-empty so validation rejects it.
		{"[", true}, {"{}", true}, {`"x"`, true}, {"[] []", true},
	}
	for _, tt := range tests {
		if got := HasNonEmptyBranches(json.RawMessage(tt.raw)); got != tt.want {
			t.Errorf("HasNonEmptyBranches(%q) = %v, want %v", tt.raw, got, tt.want)
		}
		if got := (AutomationRule{Branches: json.RawMessage(tt.raw)}).HasBranches(); got != tt.want {
			t.Errorf("HasBranches(%q) = %v, want %v", tt.raw, got, tt.want)
		}
	}
}
