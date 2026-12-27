package model

import (
	"errors"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

var ErrInvalidSportColors = errors.New("expected <sport>, <sport>:<subtype> or category:<key> keys and #RRGGBB colors")

// ValidateSportColors accepts canonical sport IDs, their subtypes as sport:subtype or namespaced
// category keys, each with a full hex color.
// A null entry removes an override in a patch, but is never a stored color.
func ValidateSportColors(colors map[string]any, allowRemoval bool) error {
	if colors == nil {
		return ErrInvalidSportColors
	}
	for key, value := range colors {
		if category, ok := strings.CutPrefix(key, "category:"); ok {
			if !sport.HasCategory(category) {
				return ErrInvalidSportColors
			}
		} else if !isSportColorKey(key) {
			return ErrInvalidSportColors
		}
		if allowRemoval && value == nil {
			continue
		}
		color, ok := value.(string)
		if !ok {
			return ErrInvalidSportColors
		}
		if normalized, ok := NormalizeHexColor(color); !ok || normalized != color {
			return ErrInvalidSportColors
		}
	}
	return nil
}

func isSportColorKey(key string) bool {
	sportType, subType, hasSubType := strings.Cut(key, ":")
	def, ok := sport.GetSportDef(sportType)
	if !ok || !hasSubType {
		return ok
	}
	_, ok = def.SubTypes[subType]
	return ok
}
