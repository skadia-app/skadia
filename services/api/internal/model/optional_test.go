package model

import (
	"encoding/json"
	"testing"
)

func TestOptionalTellsMissingFromNull(t *testing.T) {
	type patch struct {
		Color Optional[string] `json:"color"`
	}
	for _, tc := range []struct {
		body  string
		set   bool
		value any
	}{
		{`{}`, false, nil},
		{`{"other":1}`, false, nil},
		{`{"color":null}`, true, nil},
		{`{"color":""}`, true, ""},
		{`{"color":"#00AA00"}`, true, "#00AA00"},
	} {
		var got patch
		if err := json.Unmarshal([]byte(tc.body), &got); err != nil {
			t.Fatalf("%s: %v", tc.body, err)
		}
		var value any
		if got.Color.Value != nil {
			value = *got.Color.Value
		}
		if got.Color.Set != tc.set || value != tc.value {
			t.Errorf("%s: set = %t, value = %v, want %t, %v", tc.body, got.Color.Set, value, tc.set, tc.value)
		}
	}
	var got patch
	if err := json.Unmarshal([]byte(`{"color":7}`), &got); err == nil {
		t.Error("a number is accepted as text")
	}
}
