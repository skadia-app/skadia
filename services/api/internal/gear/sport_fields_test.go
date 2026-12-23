package gear

import (
	"slices"
	"testing"
)

// Two skis, ropes or pairs of shoes must be told apart by more than their name.
func TestEquipmentTypesHaveDistinguishingFields(t *testing.T) {
	// Types without a customary size or design to choose from.
	plain := []string{"dive_computer", "dive_mask", "snorkel", "dive_weights", "climb.chalkbag", "other"}
	byKey := map[string]GearType{}
	for _, item := range Schema.GearTypes {
		byKey[item.Key] = item
	}
	for _, item := range Schema.GearTypes {
		fields := 0
		for current, ok := item, true; ok; current, ok = byKey[current.ParentKey] {
			fields += len(current.AttributeKeys)
		}
		if (fields == 0) != slices.Contains(plain, item.Key) {
			t.Errorf("%s offers %d fields", item.Key, fields)
		}
	}
}

func TestSportFieldsAcceptCustomaryUnits(t *testing.T) {
	for _, tt := range []struct {
		gearType string
		values   map[string]any
	}{
		{"shoes.running.trail", map[string]any{"shoes.size": "43", "shoes.width": "wide"}},
		{"ski", map[string]any{"ski.type": "touring", "length_cm": map[string]any{"value": 171.0, "unit": "cm"}}},
		{"climb.rope", map[string]any{"climb.rope_length_m": 60.0, "climb.rope_diameter": map[string]any{"value": 9.5, "unit": "mm"}}},
		{"watercraft.sup_board", map[string]any{"length_cm": map[string]any{"value": 126.0, "unit": "in"}, "watercraft.construction": "inflatable"}},
	} {
		if err := ValidateAttributes(tt.gearType, tt.values); err != nil {
			t.Errorf("%s: %v", tt.gearType, err)
		}
	}
}
