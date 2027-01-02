package database

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// HRVToday compares the HRV of the last seven days with what is normal for the
// account. A value is nil when there are too few days to tell it, which is
// different from a value of zero. Many devices are not read every day, so a single
// one of the seven days is enough for the mean. Days tells how many there are.
type HRVToday struct {
	// MeanMS is the mean of the values of the single days, today included.
	MeanMS *float64 `json:"mean_ms"`
	// BaselineMS is the mean of the days before those seven, never of the same days.
	BaselineMS *float64 `json:"baseline_ms"`
	// Days are the last seven days, today included, the oldest first.
	Days []HRVTodayDay `json:"days"`
	// Limits is nil when no reading of a device in these days has them.
	Limits *HRVLimits `json:"limits"`
}

// HRVTodayDay is the HRV value of a day, nil when it has none.
type HRVTodayDay struct {
	Date    string   `json:"date"`
	RmssdMS *float64 `json:"rmssd_ms"`
}

// HRVLimits are the limits of the normal range as the device stated them. They
// separate low, unbalanced, balanced and unbalanced above.
type HRVLimits struct {
	LowUpperMS      float64 `json:"low_upper_ms"`
	BalancedLowerMS float64 `json:"balanced_lower_ms"`
	BalancedUpperMS float64 `json:"balanced_upper_ms"`
}

const (
	hrvRecentDays      = 7
	hrvBaselineDays    = 60
	hrvMinBaselineDays = 7
)

// GetHRVToday reads the HRV of the last days up to the present day of the account.
func (db *DB) GetHRVToday(ctx context.Context, userID string) (*HRVToday, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) (*HRVToday, error) {
		today, err := r.lastDay(ctx, nil)
		if err != nil {
			return nil, err
		}
		profile, err := r.accountProfile(ctx)
		if err != nil {
			return nil, err
		}
		first := today.AddDate(0, 0, 1-hrvRecentDays-hrvBaselineDays)
		days, err := HRVDays(ctx, r.tx, r.userID, first.Format(time.DateOnly), today.Format(time.DateOnly), profile.TimeZone, nil)
		if err != nil {
			return nil, fmt.Errorf("get hrv of today: %w", err)
		}
		result := hrvToday(days, today)
		readings, err := ReadHealthHRV(ctx, r.tx, r.userID, profile.TimeZone, result.Days[0].Date, today.Format(time.DateOnly))
		if err != nil {
			return nil, fmt.Errorf("get hrv limits: %w", err)
		}
		result.Limits = newestHRVLimits(readings)
		return result, nil
	})
}

// newestHRVLimits needs the readings in ascending order. The reading with the
// limits need not be the value of its day.
func newestHRVLimits(readings []model.HealthHRVEntry) *HRVLimits {
	for _, e := range slices.Backward(readings) {
		if e.SeriesKind != model.HRVSnapshot || e.ExtraData == nil {
			continue
		}
		var l struct {
			LowUpper      float64 `json:"baseline_low_upper_ms"`
			BalancedLower float64 `json:"baseline_balanced_lower_ms"`
			BalancedUpper float64 `json:"baseline_balanced_upper_ms"`
		}
		if json.Unmarshal([]byte(*e.ExtraData), &l) == nil && 0 < l.LowUpper && l.LowUpper < l.BalancedLower && l.BalancedLower < l.BalancedUpper {
			return &HRVLimits{LowUpperMS: l.LowUpper, BalancedLowerMS: l.BalancedLower, BalancedUpperMS: l.BalancedUpper}
		}
	}
	return nil
}

// hrvToday needs the days in ascending order, none after today.
func hrvToday(days []HRVDay, today time.Time) *HRVToday {
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	firstRecent := day(hrvRecentDays - 1)

	result := &HRVToday{Days: make([]HRVTodayDay, hrvRecentDays)}
	index := make(map[string]int, hrvRecentDays)
	for i := range result.Days {
		result.Days[i].Date = day(hrvRecentDays - 1 - i)
		index[result.Days[i].Date] = i
	}

	var recentSum, baselineSum float64
	var recent, baseline int
	for _, d := range days {
		if d.RmssdMS == nil {
			continue
		}
		if date := d.Day.Format(time.DateOnly); date >= firstRecent {
			result.Days[index[date]].RmssdMS = d.RmssdMS
			recentSum += *d.RmssdMS
			recent++
		} else {
			baselineSum += *d.RmssdMS
			baseline++
		}
	}
	if recent == 0 {
		return result
	}
	result.MeanMS = new(recentSum / float64(recent))
	if baseline >= hrvMinBaselineDays {
		result.BaselineMS = new(baselineSum / float64(baseline))
	}
	return result
}
