package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
)

const recentTrainingDays = 7

// TrainingSums are the sums of some outings, without their lift rides.
type TrainingSums struct {
	Activities     int64   `json:"activities"`
	MovingTimeS    int64   `json:"moving_time_s"`
	DistanceM      float64 `json:"distance_m"`
	ElevationGainM float64 `json:"elevation_gain_m"`
	ElevationLossM float64 `json:"elevation_loss_m"`
	// LiftsDeducted tells which sums leave out lift rides.
	LiftsDeducted LiftsDeducted `json:"lifts_deducted"`
}

func (s *TrainingSums) add(o TrainingSums) {
	s.Activities += o.Activities
	s.MovingTimeS += o.MovingTimeS
	s.DistanceM += o.DistanceM
	s.ElevationGainM += o.ElevationGainM
	s.ElevationLossM += o.ElevationLossM
	s.LiftsDeducted.Distance = s.LiftsDeducted.Distance || o.LiftsDeducted.Distance
	s.LiftsDeducted.Ascent = s.LiftsDeducted.Ascent || o.LiftsDeducted.Ascent
	s.LiftsDeducted.Descent = s.LiftsDeducted.Descent || o.LiftsDeducted.Descent
}

// TrainingDay has the sums of the outings that began on a day.
type TrainingDay struct {
	Date string `json:"date"`
	TrainingSums
}

// RecentTraining has the present day of the account and the six before it, the
// oldest first, and their total.
type RecentTraining struct {
	Days  []TrainingDay `json:"days"`
	Total TrainingSums  `json:"total"`
}

// GetRecentTraining sums the outings of the last seven days. An outing counts
// as a whole on the local day it began, as in the totals of a year.
func (db *DB) GetRecentTraining(ctx context.Context, userID string) (*RecentTraining, error) {
	return db.recentTraining(ctx, userID, time.Now())
}

func (db *DB) recentTraining(ctx context.Context, userID string, now time.Time) (*RecentTraining, error) {
	result := &RecentTraining{Days: make([]TrainingDay, recentTrainingDays)}
	err := db.withOutingSnapshot(ctx, userID, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
		profile, err := readRequestAccountProfile(ctx, tx)
		if err != nil {
			return err
		}
		today := CalendarDay(now.In(profile.Location))
		index := make(map[string]int, recentTrainingDays)
		for i := range result.Days {
			date := today.AddDate(0, 0, i+1-recentTrainingDays).Format(time.DateOnly)
			result.Days[i].Date = date
			index[date] = i
		}

		var filter OutingFilter
		filter.LocalDates(calendar.Range{From: result.Days[0].Date, To: result.Days[recentTrainingDays-1].Date})
		filter = cal.Apply(filter)
		rows, err := tx.Query(ctx, `WITH `+CountedOutingsSQL(CountingTotals, filter)+`
			SELECT to_char(outing_day, 'YYYY-MM-DD'), COUNT(*),
			       COALESCE(SUM(moving_time_s), 0)::bigint, COALESCE(SUM(net_distance_m), 0),
			       COALESCE(SUM(net_elevation_gain_m), 0), COALESCE(SUM(net_elevation_loss_m), 0),
			       COALESCE(bool_or(net_distance_m < distance_m), false),
			       COALESCE(bool_or(net_elevation_gain_m < elevation_gain_m), false),
			       COALESCE(bool_or(net_elevation_loss_m < elevation_loss_m), false)
			FROM outings GROUP BY outing_day`, filter.QueryArgs(accountID)...)
		if err != nil {
			return err
		}
		var day string
		var s TrainingSums
		_, err = pgx.ForEachRow(rows, []any{&day, &s.Activities, &s.MovingTimeS, &s.DistanceM, &s.ElevationGainM, &s.ElevationLossM,
			&s.LiftsDeducted.Distance, &s.LiftsDeducted.Ascent, &s.LiftsDeducted.Descent}, func() error {
			result.Days[index[day]].TrainingSums = s
			result.Total.add(s)
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get recent training: %w", err)
	}
	return result, nil
}
