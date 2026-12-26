package model

import (
	"errors"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

var ErrInvalidSportColors = errors.New("expected base sport IDs and #RRGGBB colors")

// ValidateSportColors accepts only exact taxonomy keys and full hex colors.
// A null entry removes an override in a patch, but is never a stored color.
func ValidateSportColors(colors map[string]any, allowRemoval bool) error {
	if colors == nil {
		return ErrInvalidSportColors
	}
	for key, value := range colors {
		if _, ok := sport.GetSportDef(key); !ok {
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
