package garmin

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// hrvNightTime is where the HRV of a night is stored on its UTC day. The platform
// names only the day, so the time has no meaning. It differs from the times of
// entries by hand without a time (00:00 and 12:00), and no device records half
// seconds, so the night never meets another reading.
const hrvNightTime = time.Hour + 500*time.Millisecond

// HRVNight converts the HRV summary that the platform gives for a day. It has the
// form of the status message of a device, so every reader finds the weekly mean,
// the baseline and the status in the same place. Without a night mean the reading
// has no value and only keeps the weekly mean. The result is nil if the summary
// has neither. state is the one of the request, see model.ExportStateAt.
func HRVNight(userID string, s garminapi.HRVSummary, state string) (*model.HealthHRVSnapshot, error) {
	day, err := time.Parse(time.DateOnly, s.CalendarDate)
	if err != nil {
		return nil, fmt.Errorf("day of the hrv summary: %w", err)
	}
	extra := hrvStatusExtra{
		WeeklyAvgMS:         positive(s.WeeklyAvg),
		LastNightAvgMS:      positive(s.LastNightAvg),
		LastNight5MinHighMS: positive(s.LastNight5MinHigh),
		Status:              platformHRVStatus(s.Status),
	}
	if extra.WeeklyAvgMS == nil && extra.LastNightAvgMS == nil {
		return nil, nil
	}
	if b := s.Baseline; b != nil {
		extra.BaselineLowUpperMS = positive(b.LowUpper)
		extra.BaselineBalancedLowMS = positive(b.BalancedLow)
		extra.BaselineBalancedHighMS = positive(b.BalancedUpper)
	}
	raw, err := json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	return &model.HealthHRVSnapshot{
		Origin:        model.HealthOrigin{DateOnly: true, ExportState: state},
		UserID:        userID,
		MeasuredAtUTC: day.Add(hrvNightTime),
		RmssdMS:       extra.LastNightAvgMS,
		TimeOfDay:     new("morning"),
		SourceType:    "garmin",
		ExtraData:     new(string(raw)),
	}, nil
}

// positive drops a value that is not a measurement.
func positive(v *float64) *float64 {
	if v == nil || *v <= 0 {
		return nil
	}
	return v
}

// platformHRVStatus maps the status to the names of hrvStatusString.
func platformHRVStatus(status string) string {
	switch status = strings.ToLower(status); status {
	case "poor", "low", "unbalanced", "balanced":
		return status
	}
	return "none"
}
