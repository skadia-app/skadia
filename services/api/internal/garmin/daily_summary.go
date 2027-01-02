package garmin

import (
	"cmp"
	"fmt"
	"math"
	"slices"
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

// WatchDay tells which values of a watch a day has. Worn stands for any of them. An
// activity alone, which can come from any device, or goals do not count.
type WatchDay struct{ Worn, RestingPulse, BodyBattery, Oxygen bool }

// WatchDayOf reads that from the list of the platform.
func WatchDayOf(d garminapi.DailySummary) (w WatchDay) {
	if d.IncludesWellnessData != nil && !*d.IncludesWellnessData {
		return w
	}
	measured := func(values ...*float64) bool {
		return slices.ContainsFunc(values, func(v *float64) bool { return positive(v) != nil })
	}
	w.Worn = d.Movement != nil && d.Movement.Steps != nil && measured(d.Movement.Steps.Value) || d.Stress != nil && measured(d.Stress.AvgLevel)
	if h := d.HeartRate; h != nil {
		w.RestingPulse = measured(h.RestingValue)
		w.Worn = w.Worn || measured(h.RestingValue, h.MinValue, h.MaxValue)
	}
	if b := d.BodyBattery; b != nil {
		w.BodyBattery = measured(b.MinValue, b.MaxValue)
	}
	if o := d.PulseOx; o != nil {
		w.Oxygen = measured(o.AvgValue, o.MinValue, o.LatestValue)
	}
	w.Worn = w.Worn || w.BodyBattery || w.Oxygen
	return w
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
