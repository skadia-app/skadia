package gear

import (
	"testing"
	"time"
)

func TestValidGTIN(t *testing.T) {
	for _, s := range []string{"96385074", "036000291452", "4006381333931", "10614141000415"} {
		if !ValidGTIN(s) {
			t.Errorf("rejected %s", s)
		}
	}
	for _, s := range []string{"", "96385075", "4006381333932", "400638133393", "400638133393a", "123456789", "４006381333931"} {
		if ValidGTIN(s) {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestCatalogAttributeValues(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		key string
		val any
		ok  bool
	}{
		{AttributeGTIN, "4006381333931", true},
		{AttributeGTIN, "4006381333932", false},
		{AttributeManufacturerPartNumber, "CN-116", true},
		{AttributeManufacturerPartNumber, "CN-116 ", false},
		{AttributeManufacturerPartNumber, string(make([]byte, 65)), false},
		{AttributeModelYear, 1900.0, true},
		{AttributeModelYear, 2027.0, true},
		{AttributeModelYear, 2028.0, false},
		{AttributeModelYear, 1899, false},
		{AttributeModelYear, 2020.5, false},
		{"serial_number", "anything", true},
	} {
		if err := validateCatalogAttribute(tc.key, tc.val, now); (err == nil) != tc.ok {
			t.Errorf("%s=%v: %v", tc.key, tc.val, err)
		}
	}
	// Equipment types accept the catalog attributes through the system
	// schema as well.
	if err := ValidateAttributes("bike.road", map[string]any{AttributeModelYear: 2024.0, AttributeGTIN: "96385074"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAttributes("bike.road", map[string]any{AttributeGTIN: "96385075"}); err == nil {
		t.Fatal("accepted a wrong check digit")
	}
}
