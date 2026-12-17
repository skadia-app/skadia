package dataimport

import (
	"encoding/json"
	"fmt"
	"strings"
)

// nullDefaultColumns lists columns that became NOT NULL with a default after
// older exports were written. Those exports may carry an explicit NULL, which
// the target now rejects; omitting the column lets the default apply instead.
//
// This is deliberately an explicit list rather than every NOT NULL + default
// column: some tables (e.g. segment_versions eligibility_* snapshot columns)
// have BEFORE INSERT triggers that derive a value from other rows when the
// incoming value is NULL, and substituting the column default would bypass
// that derivation. The activities flags below have no such NULL-specific
// derivation: sync_system_flags_and_tags coalesces is_indoor to false before
// OR-ing in the 'Indoor' tag, so the default yields the same result.
var nullDefaultColumns = map[string]map[string]bool{
	"activities":    {"is_indoor": true, "hide_map": true, "is_round_trip": true},
	"activity_tags": {"assigned_by": true},
}

// nullFallsBackToDefault reports whether a NULL export value for table.col
// should be omitted from the INSERT so the target column default applies. The
// target metadata must confirm the column is NOT NULL and has a default.
func nullFallsBackToDefault(table, col string, targetCols []targetColumn) bool {
	if !nullDefaultColumns[table][col] {
		return false
	}
	target, ok := targetColumnByName(targetCols, col)
	return ok && !target.IsNullable && target.HasDefault
}

// convertValue coerces val into a type that pgx can bind directly.
// Maps and slices are JSON-marshalled to []byte so pgx sends them as JSONB.
// col is included in error messages for diagnostics.
func convertValue(val any, col string) (any, error) {
	if val == nil {
		return nil, nil
	}
	switch val.(type) {
	case map[string]any, []any:
		b, err := json.Marshal(val)
		if err != nil {
			return nil, fmt.Errorf("convertValue: marshal column %q: %w", col, err)
		}
		return b, nil
	default:
		return val, nil
	}
}

func convertValueForTargetColumn(val any, col string, target targetColumn) (any, error) {
	if isPostgresArrayUDT(target.UDTName) {
		return convertArrayValue(val, col, target.UDTName)
	}
	return convertValue(val, col)
}

func isPostgresArrayUDT(udtName string) bool {
	return strings.HasPrefix(udtName, "_")
}

func convertArrayValue(val any, col, udtName string) (any, error) {
	if val == nil {
		return nil, nil
	}
	items, ok := valueSlice(val)
	if !ok {
		return val, nil
	}
	switch udtName {
	case "_text":
		out := make([]string, len(items))
		for i, item := range items {
			if item == nil {
				return nil, fmt.Errorf("convertArrayValue: column %q contains null element", col)
			}
			out[i] = fmt.Sprint(item)
		}
		return out, nil
	case "_bool":
		out := make([]bool, len(items))
		for i, item := range items {
			v, ok := item.(bool)
			if !ok {
				return nil, fmt.Errorf("convertArrayValue: column %q has non-boolean value %v", col, item)
			}
			out[i] = v
		}
		return out, nil
	case "_int2":
		out := make([]int16, len(items))
		for i, item := range items {
			n, err := int64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			if n < -32768 || n > 32767 {
				return nil, fmt.Errorf("convertArrayValue: column %q value %d overflows int2", col, n)
			}
			out[i] = int16(n)
		}
		return out, nil
	case "_int4":
		out := make([]int32, len(items))
		for i, item := range items {
			n, err := int64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			if n < -2147483648 || n > 2147483647 {
				return nil, fmt.Errorf("convertArrayValue: column %q value %d overflows int4", col, n)
			}
			out[i] = int32(n)
		}
		return out, nil
	case "_int8":
		out := make([]int64, len(items))
		for i, item := range items {
			n, err := int64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case "_float4":
		out := make([]float32, len(items))
		for i, item := range items {
			n, err := float64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			out[i] = float32(n)
		}
		return out, nil
	case "_float8":
		out := make([]float64, len(items))
		for i, item := range items {
			n, err := float64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	default:
		return nil, fmt.Errorf("convertArrayValue: unsupported SQL array type %q for column %q", udtName, col)
	}
}

func valueSlice(val any) ([]any, bool) {
	switch v := val.(type) {
	case []any:
		return v, true
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int16:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int32:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int64:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []float32:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []float64:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func int64ArrayValue(val any, col string) (int64, error) {
	switch v := val.(type) {
	case int:
		return int64(v), nil
	case int16:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case int64:
		return v, nil
	case float64:
		if v != float64(int64(v)) {
			return 0, fmt.Errorf("convertArrayValue: column %q has non-integer value %v", col, v)
		}
		return int64(v), nil
	default:
		return 0, fmt.Errorf("convertArrayValue: column %q has non-integer value %v", col, val)
	}
}

func float64ArrayValue(val any, col string) (float64, error) {
	switch v := val.(type) {
	case int:
		return float64(v), nil
	case int16:
		return float64(v), nil
	case int32:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case float32:
		return float64(v), nil
	case float64:
		return v, nil
	default:
		return 0, fmt.Errorf("convertArrayValue: column %q has non-numeric value %v", col, val)
	}
}

// marshalGeoJSON marshals a GeoJSON value (string or map) to []byte suitable
// for ST_GeomFromGeoJSON.
func marshalGeoJSON(val any) ([]byte, error) {
	switch v := val.(type) {
	case string:
		return []byte(v), nil
	default:
		return json.Marshal(v)
	}
}
