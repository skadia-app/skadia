package garmin

import (
	"cmp"
	"errors"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SleepNight converts the sleep that the platform gives for a day. state is the
// one of the request, see model.ExportStateAt. Of the scores only the one of the
// night is known. The result is nil for a day without a sleep.
func SleepNight(userID string, d garminapi.DailySleep, state string) (*model.HealthSleep, error) {
	if _, err := time.Parse(time.DateOnly, d.CalendarDate); err != nil {
		return nil, fmt.Errorf("day of the sleep: %w", err)
	}
	if d.SleepStartTimestampGMT == nil || *d.SleepStartTimestampGMT <= 0 {
		return nil, nil
	}
	if d.SleepEndTimestampGMT == nil || *d.SleepEndTimestampGMT <= 0 {
		return nil, errors.New("sleep without an end")
	}
	s := newSleepNight(userID, d.CalendarDate, state, time.UnixMilli(*d.SleepStartTimestampGMT).UTC(), time.UnixMilli(*d.SleepEndTimestampGMT).UTC())
	s.DeepSeconds, s.LightSeconds = whole(d.DeepSleepSeconds), whole(d.LightSleepSeconds)
	s.RemSeconds, s.AwakeSeconds = whole(d.RemSleepSeconds), whole(d.AwakeSleepSeconds)
	s.RespirationAvg, s.AwakeCount, s.AvgSleepStress = d.AverageRespirationValue, whole(d.AwakeCount), d.AvgSleepStress
	s.ScoreOverall = whole(d.SleepScores["overall"].Value)
	return s, nil
}

// newSleepNight starts the record of a night, also for an archive.
func newSleepNight(userID, day, state string, start, end time.Time) *model.HealthSleep {
	return &model.HealthSleep{
		Origin: model.HealthOrigin{ExportState: state}, UserID: userID, CalendarDate: day,
		SleepStartUTC: &start, SleepEndUTC: &end, SourceType: "garmin",
	}
}

// CompareNights sorts nights into the order in which they have to be stored.
// Device files may have stored a night under the day before. The latest night
// first collects its row before the night of that day needs the place, and the
// longest sleep of a day first keeps its device scores.
func CompareNights(a, b *model.HealthSleep) int {
	length := func(s *model.HealthSleep) time.Duration { return s.SleepEndUTC.Sub(*s.SleepStartUTC) }
	return cmp.Or(cmp.Compare(b.CalendarDate, a.CalendarDate), cmp.Compare(length(b), length(a)))
}
