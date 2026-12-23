package database

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// testSleep names a sleep by its day and its times in hours relative to the
// midnight at which that day begins.
type testSleep struct {
	source, day string
	from, to    float64
	deep, score int
}

func (s testSleep) record(uid string) *model.HealthSleep {
	midnight, err := time.Parse(time.DateOnly, s.day)
	if err != nil {
		panic(err)
	}
	at := func(hours float64) *time.Time {
		return new(midnight.Add(time.Duration(hours * float64(time.Hour))))
	}
	out := &model.HealthSleep{UserID: uid, CalendarDate: s.day, SleepStartUTC: at(s.from), SleepEndUTC: at(s.to), SourceType: s.source}
	if s.deep > 0 {
		out.DeepSeconds = &s.deep
	}
	if s.score > 0 {
		out.ScoreOverall = &s.score
	}
	return out
}

func sleepRows(t *testing.T, db *DB, uid string) []string {
	t.Helper()
	nights, err := db.GetHealthSleep(t.Context(), uid, "2026-03-01", "2026-03-31")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range nights {
		value := func(v *int) int {
			if v == nil {
				return 0
			}
			return *v
		}
		out = append(out, fmt.Sprintf("%s %s-%s deep %d score %d %s", n.CalendarDate, n.SleepStartUTC.UTC().Format("02T15:04"), n.SleepEndUTC.UTC().Format("02T15:04"), value(n.DeepSeconds), value(n.ScoreOverall), n.SourceType))
	}
	return out
}

var sleepScore = regexp.MustCompile(` score \d+`)

func withoutScores(rows []string) {
	for i, row := range rows {
		rows[i] = sleepScore.ReplaceAllString(row, "")
	}
}

// Export and device files describe the same nights. Every order must keep all
// nights with the values of the export at once, and a nap must not replace the
// night of its day. The score of a device file can be missing if another sleep
// held its day in between; importing the files again completes it.
func TestHealthSleepOrder(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for name, tc := range map[string]struct {
		in   []testSleep
		want []string
	}{
		"consecutive nights": {[]testSleep{
			{"garmin", "2026-03-02", -1, 7, 4000, 0}, {"garmin", "2026-03-03", -1, 7, 5000, 0},
			{"garmin_fit", "2026-03-02", -1, 7.1, 0, 81}, {"garmin_fit", "2026-03-03", -1, 7, 0, 82},
		}, []string{
			"2026-03-02 01T23:00-02T07:00 deep 4000 score 81 garmin",
			"2026-03-03 02T23:00-03T07:00 deep 5000 score 82 garmin",
		}},
		"naps": {[]testSleep{
			{"garmin", "2026-03-02", -1, 7, 4000, 0}, {"garmin", "2026-03-02", 13, 14, 600, 20},
			{"garmin_fit", "2026-03-02", 16, 16.5, 0, 30}, {"garmin_fit", "2026-03-02", -1, 7, 0, 81},
		}, []string{"2026-03-02 01T23:00-02T07:00 deep 4000 score 81 garmin"}},
		"device names another day": {[]testSleep{
			{"garmin", "2026-03-03", -8, 0.5, 4000, 0}, {"garmin_fit", "2026-03-02", 16, 24.5, 0, 81},
			{"garmin", "2026-03-02", -8, 0, 5000, 70},
		}, []string{
			"2026-03-02 01T16:00-02T00:00 deep 5000 score 70 garmin",
			"2026-03-03 02T16:00-03T00:30 deep 4000 score 81 garmin",
		}},
		"all device days one early": {[]testSleep{
			{"garmin", "2026-03-02", -10, -2, 4000, 0}, {"garmin", "2026-03-03", -11, -2, 5000, 0},
			{"garmin_fit", "2026-03-01", 14, 22, 0, 81}, {"garmin_fit", "2026-03-02", 13, 22, 0, 82},
		}, []string{
			"2026-03-02 01T14:00-01T22:00 deep 4000 score 81 garmin",
			"2026-03-03 02T13:00-02T22:00 deep 5000 score 82 garmin",
		}},
		"device night longer than both sleeps": {[]testSleep{
			{"garmin", "2026-03-02", -1, 3, 4000, 0}, {"garmin_fit", "2026-03-02", -1, 6, 0, 81}, {"garmin", "2026-03-02", 12, 17, 5000, 0},
		}, []string{"2026-03-02 02T12:00-02T17:00 deep 5000 score 0 garmin"}},
		"export splits the night": {[]testSleep{
			{"garmin", "2026-03-02", -2, 2, 4000, 0}, {"garmin", "2026-03-02", 3, 7.5, 5000, 0}, {"garmin_fit", "2026-03-02", -2, 7.5, 0, 81},
		}, []string{"2026-03-02 02T03:00-02T07:30 deep 5000 score 81 garmin"}},
		"two devices": {[]testSleep{
			{"garmin_fit", "2026-03-02", 14, 22, 0, 81}, {"garmin_fit", "2026-03-03", -10, -2, 0, 81},
		}, []string{"2026-03-03 02T14:00-02T22:00 deep 0 score 81 garmin_fit"}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, order := range permutations(len(tc.in)) {
				uid := insertHealthTestUser(t, db, "UTC")
				for pass := range 2 {
					for _, i := range order {
						if err := db.UpsertHealthSleep(t.Context(), tc.in[i].record(uid)); err != nil {
							t.Fatalf("order %v, record %d: %v", order, i, err)
						}
					}
					got, want := sleepRows(t, db, uid), slices.Clone(tc.want)
					if pass == 0 {
						withoutScores(got)
						withoutScores(want)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("order %v, pass %d:\n got %q\nwant %q", order, pass+1, got, want)
					}
				}
			}
		})
	}
}

// Earlier versions stored the nights of device files under the day on which
// they began.
func TestHealthSleepLegacyDays(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	in := []testSleep{
		{"garmin", "2026-03-02", -1, 7, 4000, 0}, {"garmin", "2026-03-03", -1, 7, 5000, 0}, {"garmin", "2026-03-04", -1, 7, 6000, 0},
		{"garmin_fit", "2026-03-03", -1, 7, 0, 82},
	}
	want := []string{
		"2026-03-02 01T23:00-02T07:00 deep 4000 score 71 garmin",
		"2026-03-03 02T23:00-03T07:00 deep 5000 score 82 garmin",
		"2026-03-04 03T23:00-04T07:00 deep 6000 score 73 garmin",
	}
	for _, order := range permutations(len(in)) {
		uid := insertHealthTestUser(t, db, "UTC")
		for i := range 3 {
			start := time.Date(2026, 3, 1+i, 23, 0, 0, 0, time.UTC)
			if _, err := db.Pool.Exec(t.Context(), `INSERT INTO health_sleep(user_id,calendar_date,source_type,sleep_start_utc,sleep_end_utc,score_overall)
			  VALUES ($1,$2,'garmin_fit',$3,$4,$5)`, uid, start.Format(time.DateOnly), start, start.Add(8*time.Hour), 71+i); err != nil {
				t.Fatal(err)
			}
		}
		for _, i := range order {
			if err := db.UpsertHealthSleep(t.Context(), in[i].record(uid)); err != nil {
				t.Fatalf("order %v, record %d: %v", order, i, err)
			}
		}
		if got := sleepRows(t, db, uid); !reflect.DeepEqual(got, want) {
			t.Fatalf("order %v:\n got %q\nwant %q", order, got, want)
		}
	}
}

// Replacing a nap by the night keeps what a person has confirmed for the day.
func TestHealthSleepKeepsConfirmedValues(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	nap, night := testSleep{"garmin", "2026-03-02", 13, 14, 600, 20}, testSleep{"garmin", "2026-03-02", -1, 7, 4000, 0}
	confirmed := &model.HealthSleep{UserID: uid, CalendarDate: "2026-03-02", DeepSeconds: new(3000), SourceType: "manual_override"}
	for _, s := range []*model.HealthSleep{nap.record(uid), confirmed, night.record(uid)} {
		if err := db.UpsertHealthSleep(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"2026-03-02 01T23:00-02T07:00 deep 3000 score 0 manual_override"}
	if got := sleepRows(t, db, uid); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// An app entry waits while an import moves the nights of the same account.
func TestMobileSleepWaitsForImport(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	uid := insertHealthTestUser(t, db, "UTC")
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockSleep(t.Context(), tx, uid); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*model.HealthSleep{
		"night":  testSleep{"mobile", "2026-03-02", -1, 7, 4000, 0}.record(uid),
		"stages": {UserID: uid, CalendarDate: "2026-03-02", DeepSeconds: new(4000), SourceType: "mobile"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		if err := db.UpsertMobileSleep(ctx, s); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want to wait for the lock", name, err)
		}
		cancel()
	}
}
