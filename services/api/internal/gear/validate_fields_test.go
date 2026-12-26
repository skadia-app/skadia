package gear

import (
	"strings"
	"testing"
)

func TestValidateGearFieldsSharedEntryPoint(t *testing.T) {
	if !IsLegacyGearType("e_bike") {
		t.Fatal("IsLegacyGearType(e_bike) = false, want true")
	}
	if IsLegacyGearType("bike.road") {
		t.Fatal("IsLegacyGearType(bike.road) = true, want false")
	}

	// Standard gear type: valid attributes pass, disallowed key fails safely.
	if verr := ValidateGearFields(Schema, "dive_tank", map[string]any{
		"volume":        map[string]any{"value": 12.0, "unit": "l"},
		"serial_number": "SN-42",
	}); verr != nil {
		t.Fatalf("valid dive_tank attributes rejected: %v", verr)
	}

	// Legacy type e_bike stays accepted through the shared entry point.
	if verr := ValidateGearFields(Schema, "e_bike", map[string]any{}); verr != nil {
		t.Fatalf("legacy e_bike attributes rejected: %v", verr)
	}

	customSchema := Schema
	customSchema.Attributes = append(append([]Attribute{}, Schema.Attributes...),
		Attribute{Key: "test.strict_enum", ValueType: "enum", OptionSetKey: "yes_no"},
		Attribute{Key: "test.strict_multi", ValueType: "multi_enum", OptionSetKey: "yes_no"},
		Attribute{
			Key:       "test.details",
			ValueType: "object",
			Subfields: []Attribute{{Key: "known_sub", ValueType: "string"}},
		},
	)
	customSchema.GearTypes = append(append([]GearType{}, Schema.GearTypes...), GearType{
		Key:           "test.gear",
		Scope:         "other",
		AttributeKeys: []string{"test.strict_enum", "test.strict_multi", "test.details"},
	})

	// SafeMessage names only schema-defined keys and a fixed reason, never
	// leaking stored values or unknown caller-supplied key names.
	secret := "SECRET-VALUE-999"
	for _, tc := range []struct {
		name         string
		schema       GearSchema
		typeKey      string
		attrs        map[string]any
		wantField    string
		forbidSubstr string
	}{
		{
			name:      "unknown enum option",
			schema:    customSchema,
			typeKey:   "test.gear",
			attrs:     map[string]any{"test.strict_enum": secret},
			wantField: "test.strict_enum",
		},
		{
			name:      "unknown multi_enum option",
			schema:    customSchema,
			typeKey:   "test.gear",
			attrs:     map[string]any{"test.strict_multi": []any{secret}},
			wantField: "test.strict_multi",
		},
		{
			name:      "duplicate multi_enum value",
			schema:    customSchema,
			typeKey:   "test.gear",
			attrs:     map[string]any{"test.strict_multi": []any{"yes", "yes"}},
			wantField: "test.strict_multi",
		},
		{
			name:      "unsupported unit",
			schema:    Schema,
			typeKey:   "dive_tank",
			attrs:     map[string]any{"volume": map[string]any{"value": 12.0, "unit": secret}},
			wantField: "volume",
		},
		{
			name:      "known disallowed attribute",
			schema:    Schema,
			typeKey:   "dive_tank",
			attrs:     map[string]any{"bike.frame_material": secret},
			wantField: "bike.frame_material",
		},
		{
			name:         "unknown attribute name is omitted from SafeMessage",
			schema:       Schema,
			typeKey:      "dive_tank",
			attrs:        map[string]any{"TAG_NOT_FOUND": secret},
			forbidSubstr: "TAG_NOT_FOUND",
		},
		{
			name:         "unknown subfield omits unknown subfield key but names known parent",
			schema:       customSchema,
			typeKey:      "test.gear",
			attrs:        map[string]any{"test.details": map[string]any{"TAG_NOT_FOUND": secret}},
			wantField:    "test.details",
			forbidSubstr: "TAG_NOT_FOUND",
		},
		{
			name:      "invalid gtin",
			schema:    Schema,
			typeKey:   "dive_tank",
			attrs:     map[string]any{AttributeGTIN: secret},
			wantField: AttributeGTIN,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verr := ValidateGearFields(tc.schema, tc.typeKey, tc.attrs)
			if verr == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
			safe := verr.SafeMessage()
			if tc.wantField != "" && !strings.Contains(safe, tc.wantField) {
				t.Errorf("SafeMessage() = %q, want field %q", safe, tc.wantField)
			}
			if tc.forbidSubstr != "" && strings.Contains(safe, tc.forbidSubstr) {
				t.Errorf("SafeMessage() echoed forbidden key %q: %q", tc.forbidSubstr, safe)
			}
			if strings.Contains(safe, secret) {
				t.Errorf("SafeMessage() leaked value %q: %q", secret, safe)
			}
		})
	}

	if verr := ValidateAttributes("dive_tank", map[string]any{"TAG_NOT_FOUND": secret}); verr == nil {
		t.Fatal("expected ValidateAttributes unknown attribute error")
	} else if strings.Contains(verr.SafeMessage(), "TAG_NOT_FOUND") {
		t.Fatalf("ValidateAttributes SafeMessage() echoed unknown key: %q", verr.SafeMessage())
	}

	if verr := ValidateModifiers(map[string]any{"TAG_NOT_FOUND": true}); verr == nil {
		t.Fatal("expected unknown modifier validation error")
	} else if strings.Contains(verr.SafeMessage(), "TAG_NOT_FOUND") {
		t.Fatalf("ValidateModifiers SafeMessage() echoed unknown key: %q", verr.SafeMessage())
	}
}
