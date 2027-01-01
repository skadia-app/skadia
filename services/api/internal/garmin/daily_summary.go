package garmin

import (
	"cmp"
	"fmt"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// DailySummary converts a day from the list of the platform. state is the one of
// the request, see model.ExportStateAt. The result is nil for a day on which
// nothing was measured or entered.
func DailySummary(userID string, d garminapi.DailySummary, state string) (*model.HealthDailySummary, error) {
	if _, err := time.Parse(time.DateOnly, d.CalendarDate); err != nil {
		return nil, fmt.Errorf("day of the summary: %w", err)
	}
	s := newDailySummary(userID, d.CalendarDate, state)
	if m := d.Movement; m != nil && m.Steps != nil {
		s.TotalSteps, s.StepGoal, s.TotalDistanceM = whole(m.Steps.Value), whole(m.Steps.Goal), m.Steps.DistanceInMeters
	}
	if c := d.Calories; c != nil {
		s.TotalCalories, s.ActiveCalories, s.BmrCalories = c.BurnedTotal, c.BurnedActive, c.BurnedResting
	}
	if h := d.HeartRate; h != nil {
		s.RestingHeartRate, s.MinHeartRate, s.MaxHeartRate = validBPM(whole(h.RestingValue)), whole(h.MinValue), whole(h.MaxValue)
	}
	if d.Stress != nil && d.Stress.AvgLevel != nil && *d.Stress.AvgLevel >= 0 {
		s.StressAvg = d.Stress.AvgLevel
	}
	if b := d.BodyBattery; b != nil {
		s.BodyBatteryMin, s.BodyBatteryMax = whole(b.MinValue), whole(b.MaxValue)
	}
	if h := d.Hydration; h != nil {
		s.HydrationML = positive(h.ConsumedInFractionalMl)
		s.HydrationGoalML = cmp.Or(positive(h.GoalInMl), positive(h.GoalInFractionalMl))
	}
	if !hasReadings(s) {
		return nil, nil
	}
	return s, nil
}

// Worn reports whether the day has values of a watch. An activity alone, which
// can come from any device, or goals do not count.
func Worn(d garminapi.DailySummary) bool {
	if d.IncludesWellnessData != nil && !*d.IncludesWellnessData {
		return false
	}
	var values []*float64
	if d.Movement != nil && d.Movement.Steps != nil {
		values = append(values, d.Movement.Steps.Value)
	}
	if d.HeartRate != nil {
		values = append(values, d.HeartRate.RestingValue, d.HeartRate.MinValue, d.HeartRate.MaxValue)
	}
	if d.Stress != nil {
		values = append(values, d.Stress.AvgLevel)
	}
	if d.BodyBattery != nil {
		values = append(values, d.BodyBattery.MaxValue)
	}
	for _, v := range values {
		if positive(v) != nil {
			return true
		}
	}
	return false
}

// newDailySummary starts the record of a day, also for an archive. The resting
// pulse of a day that was still running is provisional.
func newDailySummary(userID, day, state string) *model.HealthDailySummary {
	s := &model.HealthDailySummary{Origin: model.HealthOrigin{ExportState: state}, UserID: userID, CalendarDate: day, SourceType: "garmin"}
	if model.RunningInExport(day, state) {
		s.Origin.Provisional = []string{"resting_heart_rate", "resting_heart_rate_7d_avg"}
	}
	return s
}

// whole rounds a value of the platform. One that no column can hold is left out.
func whole(v *float64) *int {
	if v == nil || *v < 0 || *v > math.MaxInt32 {
		return nil
	}
	return new(int(math.Round(*v)))
}
