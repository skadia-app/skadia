package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func legacyExportedRecorder(row map[string]any) bool {
	if row["serial_number"] == nil {
		return false
	}
	deviceType, _ := stringVal(row["type"])
	manufacturer, _ := int64ArrayValue(row["manufacturer_id"], "manufacturer_id")
	product, _ := int64ArrayValue(row["product_id"], "product_id")
	return model.IsExportedRecorder(deviceType, int(manufacturer), int(product))
}

// Rules are imported after devices. Scan their references once, before the
// first legacy recorder is matched to a device in the target account.
func referencedRecorders(ctx context.Context, source Source) (map[string]bool, error) {
	paths, err := source.ListFiles()
	if err != nil {
		return nil, err
	}
	refs := make(map[string]bool)
	for _, path := range []string{"data/device_value_rules.json", "data/automation_rules.json"} {
		if !slices.Contains(paths, path) {
			continue
		}
		rc, err := source.OpenDataStream(path)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		dec := json.NewDecoder(rc)
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if token == nil {
			continue
		}
		if token != json.Delim('[') {
			return nil, fmt.Errorf("expected array in %s", path)
		}
		for dec.More() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			var row map[string]any
			if err := dec.Decode(&row); err != nil {
				return nil, err
			}
			if id, ok := row["device_id"].(string); ok {
				refs[strings.ToLower(id)] = true
			}
			if err := mapRuleConditionIDs(row, func(kind, id string) string {
				if kind == "device" {
					refs[strings.ToLower(id)] = true
				}
				return id
			}); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

var conditionReferenceKinds = func() map[string]string {
	kinds := make(map[string]string)
	for _, f := range rules.Fields {
		if f.Reference != "" {
			kinds[f.Field] = f.Reference
		}
	}
	return kinds
}()

// Scalar and list operands store IDs under "value". Object operands with
// explicit keys such as segment_id are handled separately by walkAndRemap.
// Older exports can encode JSON columns as text.
func mapRuleConditionIDs(row map[string]any, mapID func(kind, id string) string) error {
	for _, col := range []string{"conditions", "condition_groups", "branches"} {
		value := row[col]
		switch value.(type) {
		case string, json.RawMessage:
			raw, _, err := rawMessageFromRowValue(value)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
			row[col] = value
		}
		walkRuleConditionIDs(value, mapID)
	}
	return nil
}

func walkRuleConditionIDs(value any, mapID func(kind, id string) string) {
	switch v := value.(type) {
	case []any:
		for _, child := range v {
			walkRuleConditionIDs(child, mapID)
		}
	case map[string]any:
		field, _ := v["field"].(string)
		if kind := conditionReferenceKinds[field]; kind != "" {
			switch ids := v["value"].(type) {
			case string:
				v["value"] = mapID(kind, ids)
			case []any:
				for i, id := range ids {
					if s, ok := id.(string); ok {
						ids[i] = mapID(kind, s)
					}
				}
			}
			return
		}
		for _, child := range v {
			walkRuleConditionIDs(child, mapID)
		}
	}
}
