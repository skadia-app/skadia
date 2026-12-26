package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A night without stages lasts from falling asleep to waking, and every reader
// reports the same time asleep.
func TestSleepDurationInEveryReader(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	day := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		deep, light, rem, awake any
		window                  string
		want                    int // minutes, -1 if unknown
	}{
		"stages without the time awake": {3600, 14400, 5400, 1800, "8 hours", 390},
		"one stage":                     {nil, 18000, nil, nil, "8 hours", 300},
		"no stages":                     {nil, nil, nil, nil, "7 hours 30 minutes", 450},
		"empty stages":                  {0, 0, 0, nil, "7 hours", 420},
		"score only":                    {nil, nil, nil, nil, "0", -1},
	} {
		t.Run(name, func(t *testing.T) {
			uid := insertHealthTestUser(t, db, "UTC")
			if _, err := db.Pool.Exec(t.Context(), `INSERT INTO health_sleep
				(user_id, calendar_date, sleep_start_utc, sleep_end_utc, deep_seconds, light_seconds, rem_seconds, awake_seconds, score_overall)
				VALUES ($1, '2026-06-15', '2026-06-14T22:00:00Z', '2026-06-14T22:00:00Z'::timestamptz + $2::text::interval, $3, $4, $5, $6, 80)`,
				uid, tc.window, tc.deep, tc.light, tc.rem, tc.awake); err != nil {
				t.Fatal(err)
			}
			check := func(reader string, minutes *int) {
				t.Helper()
				got := -1
				if minutes != nil {
					got = *minutes
				}
				if got != tc.want {
					t.Errorf("%s = %d min, want %d", reader, got, tc.want)
				}
			}

			latest, err := latestHealthRow(t.Context(), db, uid, sleepRecords)
			if err != nil {
				t.Fatal(err)
			}
			check("latest night", wholeMinutes(latest.SleepSeconds))

			points, err := db.GetSleepAnalytics(t.Context(), uid, day, &day)
			if err != nil || len(points) != 1 {
				t.Fatalf("sleep analysis = %v, %v", points, err)
			}
			check("sleep analysis", points[0].DurationMin)

			type sleepMetrics struct{ duration, score *HealthMetric }
			metrics, err := healthValue(t.Context(), db, uid, func(r *healthRead) (sleepMetrics, error) {
				duration, score, err := healthMetricsFromSleep(t.Context(), r, day, day)
				return sleepMetrics{duration, score}, err
			})
			if err != nil || metrics.score == nil {
				t.Fatalf("health metrics: score %v, %v", metrics.score, err)
			}
			var minutes *int
			if metrics.duration != nil {
				minutes = new(int(metrics.duration.Current))
			}
			check("health metrics", minutes)

			activity, err := db.GetHealthContextForActivity(t.Context(), uid, insertHealthTestActivity(t, db, uid, day.Add(10*time.Hour)))
			if err != nil || activity == nil || activity.SleepScore == nil {
				t.Fatalf("health context of an activity = %v, %v", activity, err)
			}
			check("health context of an activity", activity.SleepDurationMin)
		})
	}
}
