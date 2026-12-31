package garminapi

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

// Days are calendar days of the account. A period includes its first and last
// day. Longer periods than Garmin documents are ErrInvalidRequest.

// getDays reads a list for a period that is part of the path.
func getDays[T any](ctx context.Context, s *Session, path string, first, last time.Time, most int) ([]T, error) {
	from, to, err := period(first, last, most)
	if err != nil {
		return nil, err
	}
	return getList[T](ctx, s, path+"/"+from+"/"+to, nil)
}

// DailySummaries returns movement, energy, pulse, stress and more for up to 365
// days. Tried with a real account.
func (s *Session) DailySummaries(ctx context.Context, first, last time.Time) (*DailySummaries, error) {
	from, to, err := period(first, last, 365)
	if err != nil {
		return nil, err
	}
	return getObject[DailySummaries](ctx, s, "/usersummary-service/v2/dailysummaries", url.Values{"startDate": {from}, "endDate": {to}})
}

// DaySummary returns the older form of the summary for one day. Tried with a
// real account.
func (s *Session) DaySummary(ctx context.Context, date time.Time) (*DaySummary, error) {
	return getObject[DaySummary](ctx, s, "/usersummary-service/usersummary/daily", url.Values{"calendarDate": {day(date)}})
}

// Steps returns the steps of up to 28 days. Tried with a real account.
func (s *Session) Steps(ctx context.Context, first, last time.Time) ([]DailySteps, error) {
	return getDays[DailySteps](ctx, s, "/usersummary-service/stats/steps/daily", first, last, 28)
}

// Stress returns the stress of up to 28 days. Tried with a real account.
func (s *Session) Stress(ctx context.Context, first, last time.Time) ([]DailyStress, error) {
	return getDays[DailyStress](ctx, s, "/usersummary-service/stats/stress/daily", first, last, 28)
}

// Hydration returns what was drunk on up to 31 days. Tried with a real
// account; the form of an entry follows the description only.
func (s *Session) Hydration(ctx context.Context, first, last time.Time) ([]DailyHydration, error) {
	return getDays[DailyHydration](ctx, s, "/usersummary-service/stats/hydration/daily", first, last, 31)
}

// Sleep returns the sleep of one night, by the day it ended. Its times are
// milliseconds. Tried with a real account.
func (s *Session) Sleep(ctx context.Context, date time.Time) (*DailySleep, error) {
	return getObject[DailySleep](ctx, s, "/sleep-service/sleep/dailySleep", url.Values{"date": {day(date)}})
}

// SleepSummaries returns the sleep of up to 31 nights. Tried with a real
// account.
func (s *Session) SleepSummaries(ctx context.Context, first, last time.Time) ([]DailySleep, error) {
	from, to, err := period(first, last, 31)
	if err != nil {
		return nil, err
	}
	return getList[DailySleep](ctx, s, "/sleep-service/sleep/dailySleepSummariesByDate", url.Values{"startDate": {from}, "endDate": {to}})
}

// HRV returns the heart rate variability of one night. Tried with a real
// account; the form of the single readings follows the description only.
func (s *Session) HRV(ctx context.Context, date time.Time) (*HRVChart, error) {
	return getObject[HRVChart](ctx, s, "/hrv-service/hrv/"+day(date), nil)
}

// HRVSummaries returns the daily values of the heart rate variability for any
// period. Tried with a real account.
func (s *Session) HRVSummaries(ctx context.Context, first, last time.Time) (*HRVDailySummary, error) {
	from, to, err := period(first, last, 0)
	if err != nil {
		return nil, err
	}
	return getObject[HRVDailySummary](ctx, s, "/hrv-service/hrv/daily/"+from+"/"+to, nil)
}

// HeartRate returns the course of the pulse on one day. Tried with a real
// account.
func (s *Session) HeartRate(ctx context.Context, date time.Time) (*DailyHeartRate, error) {
	return getObject[DailyHeartRate](ctx, s, "/wellness-service/wellness/dailyHeartRate", url.Values{"date": {day(date)}})
}

// BodyBattery returns the energy level of up to 31 days. With chunks above 0
// the answer has the lowest and highest value of that many parts of a day.
// Tried with a real account.
func (s *Session) BodyBattery(ctx context.Context, first, last time.Time, chunks int) ([]BodyBatteryDailyReport, error) {
	from, to, err := period(first, last, 31)
	if err != nil {
		return nil, err
	}
	query := url.Values{"startDate": {from}, "endDate": {to}}
	if chunks > 0 {
		query.Set("chunks", strconv.Itoa(chunks))
	}
	return getList[BodyBatteryDailyReport](ctx, s, "/wellness-service/wellness/bodyBattery/reports/daily", query)
}

// SpO2 returns the oxygen saturation of one day. Tried with a real account.
func (s *Session) SpO2(ctx context.Context, date time.Time) (*DailySpO2, error) {
	return getObject[DailySpO2](ctx, s, "/wellness-service/wellness/daily/spo2acclimation/"+day(date), nil)
}

// VO2Max returns the maximal oxygen uptake for any period, for the given sports
// or for all. Tried with a real account; the form of an entry follows the
// description only.
func (s *Session) VO2Max(ctx context.Context, first, last time.Time, sports ...string) ([]MaxMet, error) {
	from, to, err := period(first, last, 0)
	if err != nil {
		return nil, err
	}
	var query url.Values
	if len(sports) > 0 {
		query = url.Values{"sport": sports}
	}
	return getList[MaxMet](ctx, s, "/metrics-service/metrics/maxmet/daily/"+from+"/"+to, query)
}

// FitnessAge returns the last fitness age up to a day. recent looks at the 28
// days before only. Tried with a real account, with recent: Garmin answers with
// one object and not with a list as described.
func (s *Session) FitnessAge(ctx context.Context, date time.Time, recent bool) (*FitnessAge, error) {
	return getObject[FitnessAge](ctx, s, "/fitnessage-service/fitnessage/v2/"+day(date), url.Values{"fullHistoryScan": {strconv.FormatBool(!recent)}})
}

// HeartRateZones returns the current zones. defaults asks for calculated zones
// if none are set. Tried with a real account.
func (s *Session) HeartRateZones(ctx context.Context, defaults bool) ([]HeartRateZones, error) {
	return getList[HeartRateZones](ctx, s, "/biometric-service/heartRateZones/v2", url.Values{"generateDefaults": {strconv.FormatBool(defaults)}})
}

// Weights returns all measurements of up to 364 days. Tried with a real
// account; the form of an entry follows the description only.
func (s *Session) Weights(ctx context.Context, first, last time.Time) ([]DateWeight, error) {
	return getDays[DateWeight](ctx, s, "/weight-service/weight/all", first, last, 364)
}

// WeightRange returns the weight for any period with its average and the
// measurements before and after. all includes every measurement of a day and not
// only the last. Tried with a real account, with all.
func (s *Session) WeightRange(ctx context.Context, first, last time.Time, all bool) (*WeightRange, error) {
	from, to, err := period(first, last, 0)
	if err != nil {
		return nil, err
	}
	return getObject[WeightRange](ctx, s, "/weight-service/weight/range/"+from+"/"+to, url.Values{"includeAll": {strconv.FormatBool(all)}})
}

// WeightGoals returns the goals that apply in any period. Tried with a real
// account.
func (s *Session) WeightGoals(ctx context.Context, first, last time.Time) (*WeightGoals, error) {
	from, to, err := period(first, last, 0)
	if err != nil {
		return nil, err
	}
	return getObject[WeightGoals](ctx, s, "/goal-service/goal/user/effective/weightgoal/"+from+"/"+to, nil)
}

// Settings returns language, time zone and units. Tried with a real account.
func (s *Session) Settings(ctx context.Context) (*UserSettings, error) {
	return getObject[UserSettings](ctx, s, "/userprofile-service/userprofile/settings", nil)
}

// NutritionOptions leaves parts of the answer out. The zero value asks for
// everything.
type NutritionOptions struct {
	WithoutGoals, WithoutNutrition, WithoutMedia bool
	MealID                                       *int64 // only this meal
}

// Nutrition returns what was eaten on one day. Follows the description only.
func (s *Session) Nutrition(ctx context.Context, date time.Time, options NutritionOptions) (*DailyNutrition, error) {
	query := url.Values{
		"includeGoals":     {strconv.FormatBool(!options.WithoutGoals)},
		"includeNutrition": {strconv.FormatBool(!options.WithoutNutrition)},
		"includeMedia":     {strconv.FormatBool(!options.WithoutMedia)},
	}
	if options.MealID != nil {
		query.Set("mealId", strconv.FormatInt(*options.MealID, 10))
	}
	return getObject[DailyNutrition](ctx, s, "/nutrition-service/food/logs/"+day(date), query)
}

// Cycle returns the menstrual cycle or pregnancy that a day belongs to. Follows
// the description only.
func (s *Session) Cycle(ctx context.Context, date time.Time) (*CycleSummary, error) {
	return getObject[CycleSummary](ctx, s, "/periodichealth-service/menstrualcycle/summary/"+day(date), nil)
}

// CycleDayOptions select parts of the answer.
type CycleDayOptions struct {
	Today                time.Time // for predictions, if set
	Reduced              bool
	WithoutBabyMovements bool
	WithAnalysis         bool
}

// CycleDay returns the entries of one day with its cycle. Follows the
// description only.
func (s *Session) CycleDay(ctx context.Context, date time.Time, options CycleDayOptions) (*CycleDay, error) {
	query := url.Values{
		"reducedResponse": {strconv.FormatBool(options.Reduced)},
		"skipbm":          {strconv.FormatBool(options.WithoutBabyMovements)},
		"includeAnalysis": {strconv.FormatBool(options.WithAnalysis)},
	}
	if !options.Today.IsZero() {
		query.Set("todayDate", day(options.Today))
	}
	return getObject[CycleDay](ctx, s, "/periodichealth-service/menstrualcycle/dayview/"+day(date), query)
}
