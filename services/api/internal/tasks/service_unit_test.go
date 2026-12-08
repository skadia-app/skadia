package tasks

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestMergeParamFields(t *testing.T) {
	def := &Definition{Key: "p", ParamFields: []ParamField{
		{Key: "mode", Kind: ParamKindEnum, Options: []string{"fast", "full"}, Default: "fast"},
		{Key: "tiles", Kind: ParamKindBool, Default: false},
	}}
	got, err := mergeParamFields(def, []byte(`{"mode":"fast","other":1}`), []byte(`{"tiles":true}`))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(got, &m)
	if m["tiles"] != true || m["mode"] != "fast" || m["other"] != float64(1) {
		t.Fatalf("merged = %s", got)
	}
	for _, bad := range []string{`{"mode":"slow"}`, `{"tiles":"yes"}`, `{"unknown":1}`, `[1]`} {
		if _, err := mergeParamFields(def, nil, []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	def.ValidateParams = func(json.RawMessage) error { return errors.New("never") }
	if _, err := mergeParamFields(def, nil, []byte(`{"tiles":true}`)); err == nil {
		t.Error("ValidateParams must run")
	}
}

func TestRunCursorRoundTrip(t *testing.T) {
	r := Run{ID: "4b7c0a8e-8a0e-4d0c-9a63-0c6f1c1f5c11", StartedAt: time.Date(2026, 12, 8, 1, 2, 3, 456789000, time.UTC)}
	ts, id, err := ParseRunCursor(RunCursor(r))
	if err != nil || !ts.Equal(r.StartedAt) || id != r.ID {
		t.Fatalf("cursor round trip = %s %s %v", ts, id, err)
	}
	if _, _, err := ParseRunCursor("x"); err == nil {
		t.Fatal("bad cursor")
	}
}
