package database

import (
	"context"
	"fmt"
	"time"
)

// HRVToday compares the HRV of the last seven days with what is normal for the
// account. A value is nil when there are too few days to tell it, which is
// different from a value of zero.
type HRVToday struct {
	// MeanMS is the mean of the values of the single days, today included.
	MeanMS *float64 `json:"mean_ms"`
	// BaselineMS is the mean of the days before those seven, never of the same days.
	BaselineMS *float64 `json:"baseline_ms"`
}

const (
	hrvRecentDays      = 7
	hrvBaselineDays    = 60
	hrvMinRecentDays   = 3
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
		return hrvToday(days, today), nil
	})
}

// hrvToday needs the days in ascending order, none after today.
func hrvToday(days []HRVDay, today time.Time) *HRVToday {
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	yesterday, firstRecent := day(1), day(hrvRecentDays-1)

	var recentSum, baselineSum float64
	var recent, baseline int
	newest := ""
	for _, d := range days {
		if d.RmssdMS == nil {
			continue
		}
		newest = d.Day.Format(time.DateOnly)
		if newest >= firstRecent {
			recentSum += *d.RmssdMS
			recent++
		} else {
			baselineSum += *d.RmssdMS
			baseline++
		}
	}
	result := &HRVToday{}
	if newest < yesterday || recent < hrvMinRecentDays {
		return result
	}
	result.MeanMS = new(recentSum / float64(recent))
	if baseline >= hrvMinBaselineDays {
		result.BaselineMS = new(baselineSum / float64(baseline))
	}
	return result
}
