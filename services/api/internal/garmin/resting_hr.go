package garmin

import (
	"context"
	"time"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// restingHRReading is a resting heart rate with the time of its message.
type restingHRReading struct {
	Value int
	TS    time.Time
}

// restingHR collects the resting heart rates of one FIT file by local day.
// The daily value and the 7-day mean of the device are separate quantities:
// the mean never stands in for a missing daily value.
type restingHR struct {
	Daily  map[string]restingHRReading
	Mean7d map[string]restingHRReading
}

// add reads a monitoring_hr_data message (211): field 1 is the value of the
// day, field 0 the 7-day mean.
func (r *restingHR) add(msg *proto.Message, offsets fitOffsets, account *time.Location) {
	m := mesgdef.NewMonitoringHrData(msg)
	if m.Timestamp.IsZero() || m.Timestamp.Before(minSaneTimestamp) {
		return
	}
	day := localDay(m.Timestamp, offsets.at(m.Timestamp), account)
	keepLatestReading(&r.Daily, day, m.CurrentDayRestingHeartRate, m.Timestamp)
	keepLatestReading(&r.Mean7d, day, m.RestingHeartRate, m.Timestamp)
}

// keepLatestReading spares the database superseded readings of the same file.
// It follows merge_health_metrics: the later reading, then the higher value.
func keepLatestReading(days *map[string]restingHRReading, day string, value uint8, ts time.Time) {
	if value == basetype.Uint8Invalid || !validRestingHR(int(value)) {
		return
	}
	if *days == nil {
		*days = map[string]restingHRReading{}
	}
	if old, ok := (*days)[day]; ok && (old.TS.After(ts) || old.TS.Equal(ts) && old.Value >= int(value)) {
		return
	}
	(*days)[day] = restingHRReading{Value: int(value), TS: ts}
}

func validRestingHR(bpm int) bool { return bpm > 0 && bpm < 250 }

// store writes each quantity with the time of its own reading. Usually one
// message holds both, which then take a single statement.
func (r *restingHR) store(ctx context.Context, db *database.DB, userID string, writes *fitWrites) {
	type key struct {
		day string
		at  time.Time
	}
	summaries := map[key]*model.HealthDailySummary{}
	summary := func(day string, at time.Time) *model.HealthDailySummary {
		k := key{day, at}
		if summaries[k] == nil {
			summaries[k] = &model.HealthDailySummary{
				Origin:       model.HealthOrigin{ObservedAt: at},
				UserID:       userID,
				CalendarDate: day,
				SourceType:   "garmin_fit",
			}
		}
		return summaries[k]
	}
	for day, reading := range r.Daily {
		summary(day, reading.TS).RestingHeartRate = &reading.Value
	}
	for day, reading := range r.Mean7d {
		summary(day, reading.TS).RestingHeartRate7dAvg = &reading.Value
	}
	for _, s := range summaries {
		writes.record(db.UpsertHealthDailySummary(ctx, s))
	}
}
