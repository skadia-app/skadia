package dataimport

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// Both callers must retain earlier field writes if a later JSON field fails.
// A chained mapping also catches accidentally applying the remapper twice.
func TestRulePreparationRetainsRemappedFieldsBeforeDecodeError(t *testing.T) {
	const oldID = "10000000-0000-4000-8000-000000000001"
	const mappedID = "10000000-0000-4000-8000-000000000002"
	const twiceMappedID = "10000000-0000-4000-8000-000000000003"
	for _, recommended := range []bool{false, true} {
		name := "sparse"
		if recommended {
			name = "recommended"
		}
		t.Run(name, func(t *testing.T) {
			ids := NewIDMap("source", "target")
			ids.Set(oldID, mappedID)
			ids.Set(mappedID, twiceMappedID)
			row := map[string]any{
				"actions":    json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + oldID + `"}}]`),
				"conditions": "[",
				"branches":   "[",
			}
			var result insertResult
			var err error
			if recommended {
				_, result, err = prepareRecommendedRuleReplacement(t.Context(), nil, "target", "", row, ids, nil)
			} else {
				originalCols := []string{"conditions"}
				var cols []string
				cols, result, err = prepareImportedRule(t.Context(), nil, "target", "", row, originalCols, ids, nil)
				if !slices.Equal(cols, []string{"conditions", "actions"}) || !slices.Equal(originalCols, []string{"conditions"}) {
					t.Fatalf("column state after failure: got %v, original %v", cols, originalCols)
				}
			}
			if result != failed || err == nil {
				t.Fatalf("malformed later field: result=%v err=%v", result, err)
			}
			want := []any{map[string]any{"action": "add_tag", "params": map[string]any{"tag_id": mappedID}}}
			if !reflect.DeepEqual(row["actions"], want) || row["conditions"] != "[" || row["branches"] != "[" {
				t.Fatalf("unexpected partial row: %#v", row)
			}
		})
	}
}
