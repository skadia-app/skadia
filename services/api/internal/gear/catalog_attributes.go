package gear

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// Identity attributes every type accepts without listing them: trade item
// number (EAN/GTIN) and manufacturer part number for parts and equipment,
// and the model year for equipment. They describe one item, so personal
// type defaults cannot set them.
const (
	AttributeGTIN                   = "gtin"
	AttributeManufacturerPartNumber = "manufacturer_part_number"
	AttributeModelYear              = "model_year"
)

const maxManufacturerPartNumber = 64

// CatalogAttributeKeys lists the catalog-wide attributes of parts, or of
// equipment when gear is true.
func CatalogAttributeKeys(gear bool) []string {
	if gear {
		return []string{AttributeGTIN, AttributeManufacturerPartNumber, AttributeModelYear}
	}
	return []string{AttributeGTIN, AttributeManufacturerPartNumber}
}

// validateCatalogAttribute checks the values of the catalog-wide
// attributes beyond their value type; other keys pass.
func validateCatalogAttribute(key string, val any, now time.Time) *ValidationError {
	invalid := func(safeReason, format string, args ...any) *ValidationError {
		return &ValidationError{Field: key, Code: "gear.schema_validation_failed", Message: fmt.Sprintf(format, args...), SafeReason: safeReason}
	}
	switch key {
	case AttributeGTIN:
		s, _ := val.(string)
		if !ValidGTIN(s) {
			return invalid("must be a valid 8, 12, 13, or 14 digit GTIN", "attribute %q expects 8, 12, 13 or 14 digits with a valid check digit", key)
		}
	case AttributeManufacturerPartNumber:
		s, _ := val.(string)
		if s != strings.TrimSpace(s) || s == "" || utf8.RuneCountInString(s) > maxManufacturerPartNumber {
			return invalid("must be non-empty trimmed text", "attribute %q expects trimmed text of 1 to %d characters", key, maxManufacturerPartNumber)
		}
	case AttributeModelYear:
		var n float64
		ok := true
		switch v := val.(type) {
		case float64:
			n = v
		case int:
			n = float64(v)
		case int64:
			n = float64(v)
		default:
			ok = false
		}
		if !ok || n != math.Trunc(n) || n < 1900 || n > float64(now.Year()+1) {
			return invalid("must be a valid model year", "attribute %q expects a year from 1900 to %d", key, now.Year()+1)
		}
	}
	return nil
}

// ValidGTIN reports whether s is a GTIN-8, -12, -13 or -14 with a correct
// check digit (GS1 modulo 10).
func ValidGTIN(s string) bool {
	switch len(s) {
	case 8, 12, 13, 14:
	default:
		return false
	}
	sum := 0
	for i := range len(s) {
		c := s[len(s)-1-i]
		if c < '0' || c > '9' {
			return false
		}
		d := int(c - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return sum%10 == 0
}
