package enrichment

import (
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ShouldEnrichSurfaces reports whether surface/highway enrichment should run
// for the given activity. It returns false for virtual (indoor trainer,
// treadmill) activities and for water-sport activities (diving, swimming etc.)
// where OSM road-surface matching produces nonsensical results.
//
// Reprocessing uses ShouldEnrichSurfacesData for the parsed activity.
func ShouldEnrichSurfaces(act *model.Activity) bool {
	if act.IsVirtual {
		return false
	}
	if def, ok := sport.GetSportDef(act.SportType); ok {
		return def.CategoryKey != "water"
	}
	return true
}

// ShouldEnrichSurfacesData is the *model.ActivityData variant of ShouldEnrichSurfaces.
func ShouldEnrichSurfacesData(data *model.ActivityData) bool {
	if data.IsVirtual {
		return false
	}
	if def, ok := sport.GetSportDef(data.SportType); ok {
		return def.CategoryKey != "water"
	}
	return true
}
