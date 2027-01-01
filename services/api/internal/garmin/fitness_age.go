package garmin

import (
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// FitnessAge converts the answer of the platform for a day (YYYY-MM-DD). It does
// not name the day itself. state is the one of the request, see
// model.ExportStateAt. The result is nil without a value.
func FitnessAge(userID, day string, a *garminapi.FitnessAge, state string) *model.HealthFitnessAge {
	if a == nil || positive(a.FitnessAge) == nil {
		return nil
	}
	return newFitnessAge(userID, day, state, *a.FitnessAge)
}

// newFitnessAge builds the record of a day, also for an archive.
func newFitnessAge(userID, day, state string, years float64) *model.HealthFitnessAge {
	return &model.HealthFitnessAge{
		Origin: model.HealthOrigin{ExportState: state}, UserID: userID, CalendarDate: day, FitnessAge: &years, SourceType: "garmin",
	}
}
