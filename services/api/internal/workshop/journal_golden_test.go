package workshop

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden replay summaries")

// Journals recorded in payload version 1 by earlier code, one or more for
// every operation kind. Identities in them carry the complete catalog
// defaults block. Every operation must still decode, and replay must
// reproduce the recorded summary. Fields added to the projection later are
// allowed; changed or missing values are not. Rewrite the summaries with
// -update only when a change of replay results is intended.
func TestJournalGoldenFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "journal_v1", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, ".golden.json") {
			continue
		}
		t.Run(strings.TrimSuffix(filepath.Base(file), ".json"), func(t *testing.T) {
			var fixture struct {
				Operations []Operation `json:"operations"`
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatal(err)
			}
			for _, op := range fixture.Operations {
				kinds[op.Kind] = true
				if _, err := DecodeEffects(op); err != nil {
					t.Fatalf("%s %s: %v", op.Kind, op.ID, err)
				}
			}
			p, err := Replay(fixture.Operations)
			if err != nil {
				t.Fatal(err)
			}
			got := canonicalValue(reflect.ValueOf(p))
			golden := strings.TrimSuffix(file, ".json") + ".golden.json"
			if *updateGolden {
				encoded, err := json.MarshalIndent(got, "", " ")
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, append(encoded, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			recorded, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal(recorded, &want); err != nil {
				t.Fatal(err)
			}
			// Compare in the JSON data model on both sides.
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var have any
			if err := json.Unmarshal(encoded, &have); err != nil {
				t.Fatal(err)
			}
			if diff := goldenSubset("projection", want, have); diff != "" {
				t.Fatal(diff)
			}
		})
	}
	all := []string{"takeover", "zone", "catalog", "create", "approve", "edit", "status", "move", "work", "opening",
		"share", "service", "cost", "rotation", "assignmentReview", "merge", "conversion", "cancel"}
	for _, kind := range all {
		if !kinds[kind] {
			t.Errorf("no fixture covers %q", kind)
		}
	}
}

// canonicalValue turns exported data into the JSON data model: struct
// fields by Go name, map keys formatted as text, times in RFC 3339.
func canonicalValue(v reflect.Value) any {
	switch v.Kind() {
	case reflect.Invalid:
		return nil
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return canonicalValue(v.Elem())
	case reflect.Struct:
		if t, ok := reflect.TypeAssert[time.Time](v); ok {
			return t.UTC().Format(time.RFC3339Nano)
		}
		out := map[string]any{}
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				out[f.Name] = canonicalValue(v.Field(i))
			}
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		out := map[string]any{}
		for _, k := range v.MapKeys() {
			out[fmt.Sprint(canonicalValue(k))] = canonicalValue(v.MapIndex(k))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		if raw, ok := reflect.TypeAssert[json.RawMessage](v); ok {
			return string(raw)
		}
		fallthrough
	case reflect.Array:
		out := make([]any, v.Len())
		for i := range out {
			out[i] = canonicalValue(v.Index(i))
		}
		return out
	default:
		return v.Interface()
	}
}

// goldenSubset reports the first value of want that have lacks or differs
// in. Object members only present in have are additions and pass.
func goldenSubset(path string, want, have any) string {
	switch w := want.(type) {
	case map[string]any:
		h, ok := have.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: want object, have %v", path, have)
		}
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range w {
				if !yield(k) {
					return
				}
			}
		}) {
			hv, found := h[k]
			if !found {
				return fmt.Sprintf("%s.%s: missing", path, k)
			}
			if diff := goldenSubset(path+"."+k, w[k], hv); diff != "" {
				return diff
			}
		}
		return ""
	case []any:
		h, ok := have.([]any)
		if !ok || len(h) != len(w) {
			return fmt.Sprintf("%s: want %d items, have %d", path, len(w), len(h))
		}
		for i := range w {
			if diff := goldenSubset(fmt.Sprintf("%s[%d]", path, i), w[i], h[i]); diff != "" {
				return diff
			}
		}
		return ""
	default:
		if !reflect.DeepEqual(want, have) {
			return fmt.Sprintf("%s: want %v, have %v", path, want, have)
		}
		return ""
	}
}
