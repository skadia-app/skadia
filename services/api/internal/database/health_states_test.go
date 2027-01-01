package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// restingReading is a resting heart rate of 2026-06-15 from one source. state is
// the day of an archive, fetched the moment at which the platform was asked.
type restingReading struct {
	source  string
	state   string
	fetched string
	value   int
}

func (r restingReading) summary(t *testing.T, uid string, zone *time.Location) *model.HealthDailySummary {
	t.Helper()
	const day = "2026-06-15"
	s := &model.HealthDailySummary{UserID: uid, CalendarDate: day, RestingHeartRate: &r.value, SourceType: r.source}
	switch r.source {
	case "garmin_fit":
		s.Origin.ObservedAt = hrvTime(t, r.fetched)
	case "garmin":
		s.Origin.ExportState = r.state
		if r.fetched != "" {
			s.Origin.ExportState = model.ExportStateAt(hrvTime(t, r.fetched).In(zone))
		}
		if model.RunningInExport(day, s.Origin.ExportState) {
			s.Origin.Provisional = []string{"resting_heart_rate"}
		}
	}
	return s
}

// Archive, fetch and device file of one day give the same value in every order:
// the newer state counts, also for a lower value, and a day that was still
// running in the account zone gives way to the device file.
func TestHealthStateOfArchiveAndFetch(t *testing.T) {
	seed, db := &DB{Pool: testdb.Open(t)}, strictDB(t)
	device := restingReading{"garmin_fit", "", "2026-06-15T09:00:00Z", 58}
	for name, tc := range map[string]struct {
		zone     string
		readings []restingReading
		want     int
	}{
		"fetch lowers the archive":      {"UTC", []restingReading{{"garmin", "2026-06-16", "", 52}, {"garmin", "", "2026-06-16T08:00:00Z", 47}, device}, 47},
		"newer archive":                 {"UTC", []restingReading{{"garmin", "2026-06-17", "", 46}, {"garmin", "", "2026-06-16T08:00:00Z", 47}, device}, 46},
		"older archive":                 {"UTC", []restingReading{{"garmin", "2026-06-16", "", 53}, {"garmin", "", "2026-06-17T08:00:00Z", 47}, device}, 47},
		"later fetch of a day":          {"UTC", []restingReading{{"garmin", "", "2026-06-16T08:00:00Z", 53}, {"garmin", "", "2026-06-16T19:00:00Z", 47}, {"garmin", "2026-06-16", "", 55}}, 47},
		"running day":                   {"UTC", []restingReading{{"garmin", "2026-06-15", "", 52}, {"garmin", "", "2026-06-15T23:59:00Z", 47}, device}, 58},
		"running day without a device":  {"UTC", []restingReading{{"garmin", "2026-06-15", "", 52}, {"garmin", "", "2026-06-15T23:59:00Z", 47}}, 47},
		"just after midnight":           {"Europe/Berlin", []restingReading{{"garmin", "", "2026-06-15T21:55:00Z", 52}, {"garmin", "", "2026-06-15T22:05:00Z", 47}, device}, 47},
		"west, next day in UTC":         {"America/Los_Angeles", []restingReading{{"garmin", "", "2026-06-16T03:30:00Z", 47}, {"garmin", "2026-06-15", "", 52}, device}, 58},
		"west, after midnight":          {"America/Los_Angeles", []restingReading{{"garmin", "", "2026-06-16T07:01:00Z", 47}, {"garmin", "2026-06-15", "", 52}, device}, 47},
		"east, still the day in UTC":    {"Pacific/Kiritimati", []restingReading{{"garmin", "", "2026-06-15T10:01:00Z", 47}, {"garmin", "2026-06-15", "", 52}, device}, 47},
		"confirmed by a person":         {"UTC", []restingReading{{"manual_override", "", "", 44}, {"garmin", "", "2026-06-16T08:00:00Z", 47}, {"garmin", "2026-06-17", "", 52}, device}, 44},
		"other sources behind a device": {"UTC", []restingReading{{"mobile", "", "", 44}, {"garmin", "", "2026-06-15T08:00:00Z", 47}, device}, 58},
	} {
		t.Run(name, func(t *testing.T) {
			zone, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			for _, order := range permutations(len(tc.readings)) {
				uid := insertHealthTestUser(t, seed, tc.zone)
				ctx := dbaccount.As(t.Context(), uid)
				for pass := range 2 {
					for _, i := range order {
						if err := db.UpsertHealthDailySummary(ctx, tc.readings[i].summary(t, uid, zone)); err != nil {
							t.Fatal(err)
						}
					}
					days, err := db.GetHealthDailySummaries(ctx, uid, "2026-06-15", "2026-06-15")
					if err != nil || len(days) != 1 || *days[0].RestingHeartRate != tc.want {
						t.Fatalf("order %v, pass %d: %+v %v, want %d", order, pass, days, err, tc.want)
					}
				}
			}
		})
	}
}
