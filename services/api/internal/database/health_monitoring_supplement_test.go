package database

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// course builds samples of one kind (pulse, battery or oxygen) from texts like
// "10:00:20 61", on a day in May 2026.
func course(t *testing.T, user, kind string, readings ...string) []model.MonitoringSample {
	t.Helper()
	var samples []model.MonitoringSample
	for _, reading := range readings {
		clock, text, _ := strings.Cut(reading, " ")
		at, err := time.Parse(time.DateTime, "2026-05-10 "+clock)
		if err != nil {
			t.Fatal(err)
		}
		var value int16
		if _, err := fmt.Sscan(text, &value); err != nil {
			t.Fatal(err)
		}
		s := model.MonitoringSample{UserID: user, TS: at}
		switch kind {
		case "pulse":
			s.HeartRate = &value
		case "battery":
			s.BodyBattery = &value
		case "oxygen":
			s.SpO2Pct = &value
		default:
			t.Fatalf("unknown kind %s", kind)
		}
		samples = append(samples, s)
	}
	return samples
}

// storedCourse is the reverse of course for what the day chart reads.
func storedCourse(t *testing.T, db *DB, ctx context.Context, user, kind string) []string {
	t.Helper()
	from := time.Date(2026, 5, 9, 0, 0, 0, 0, time.UTC)
	samples, err := db.GetMonitoringSamples(ctx, user, from, from.AddDate(0, 0, 3))
	if err != nil {
		t.Fatal(err)
	}
	list := []string{}
	for _, s := range samples {
		value := map[string]*int16{"pulse": s.HeartRate, "battery": s.BodyBattery, "oxygen": s.SpO2Pct}[kind]
		if value != nil {
			list = append(list, fmt.Sprintf("%s %d", s.TS.UTC().Format(time.TimeOnly), *value))
		}
	}
	return list
}

func TestPlatformCourseFillsGaps(t *testing.T) {
	seed := &DB{Pool: testdb.Open(t)}
	db := strictDB(t)
	type write struct {
		device bool
		kind   string
		course []string
		added  int
	}
	for name, tc := range map[string]struct {
		writes []write
		want   map[string][]string
	}{
		"device first": {[]write{
			{device: true, kind: "pulse", course: []string{"10:00:20 60", "10:02:00 62"}},
			{kind: "pulse", course: []string{"10:00:00 90", "10:02:00 91", "10:04:00 64"}, added: 1},
		}, map[string][]string{"pulse": {"10:00:20 60", "10:02:00 62", "10:04:00 64"}}},
		"platform first": {[]write{
			{kind: "pulse", course: []string{"10:00:00 90", "10:02:00 91"}, added: 2},
			{device: true, kind: "pulse", course: []string{"10:00:20 60", "10:02:00 62"}},
			{kind: "pulse", course: []string{"10:00:00 90", "10:02:00 91"}},
		}, map[string][]string{"pulse": {"10:00:00 90", "10:00:20 60", "10:02:00 62"}}},
		"higher oxygen counts": {[]write{
			{kind: "oxygen", course: []string{"10:00:00 97", "10:01:00 93"}, added: 2},
			{device: true, kind: "oxygen", course: []string{"10:00:00 95", "10:01:00 96"}},
			{kind: "oxygen", course: []string{"10:00:00 99"}},
		}, map[string][]string{"oxygen": {"10:00:00 97", "10:01:00 96"}}},
		"other kinds do not take the minute": {[]write{
			{device: true, kind: "pulse", course: []string{"10:00:00 60", "10:03:10 61"}},
			{kind: "battery", course: []string{"10:00:00 80", "10:03:00 79"}, added: 2},
			{kind: "oxygen", course: []string{"10:00:00 96"}, added: 1},
		}, map[string][]string{"pulse": {"10:00:00 60", "10:03:10 61"}, "battery": {"10:00:00 80", "10:03:00 79"}, "oxygen": {"10:00:00 96"}}},
		"morning and evening": {[]write{
			{kind: "battery", course: []string{"06:00:00 80", "06:03:00 81"}, added: 2},
			{kind: "battery", course: []string{"06:00:00 80", "06:03:00 82", "18:00:00 30"}, added: 1},
			{kind: "battery", course: []string{"06:00:00 80", "06:03:00 82", "18:00:00 30"}},
		}, map[string][]string{"battery": {"06:00:00 80", "06:03:00 81", "18:00:00 30"}}},
		"unsorted with a minute named twice": {[]write{
			{kind: "pulse", course: []string{"10:02:00 62", "10:00:30 61", "10:00:00 60", "10:02:00 99"}, added: 2},
		}, map[string][]string{"pulse": {"10:00:00 60", "10:02:00 62"}}},
		"first and last minute": {[]write{
			{device: true, kind: "pulse", course: []string{"10:00:00 60", "10:05:59 61"}},
			{kind: "pulse", course: []string{"10:00:59 90", "10:05:00 91"}},
		}, map[string][]string{"pulse": {"10:00:00 60", "10:05:59 61"}}},
		"nothing to store": {[]write{{kind: "pulse"}}, map[string][]string{"pulse": {}}},
	} {
		t.Run(name, func(t *testing.T) {
			user, other := newMonitoringDaysUser(t, seed, "Europe/Berlin"), newMonitoringDaysUser(t, seed, "Europe/Berlin")
			ctx := dbaccount.As(t.Context(), user)
			// Samples of another account take no minute.
			if err := db.InsertMonitoringSamples(dbaccount.As(t.Context(), other), course(t, other, "pulse", "10:04:00 180")); err != nil {
				t.Fatal(err)
			}
			for i, w := range tc.writes {
				samples := course(t, user, w.kind, w.course...)
				if w.device {
					if err := db.InsertMonitoringSamples(ctx, samples); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if added, err := db.SupplementMonitoringSamples(ctx, user, samples); err != nil || added != w.added {
					t.Errorf("write %d: added %d, %v, want %d", i+1, added, err, w.added)
				}
			}
			for kind, want := range tc.want {
				if got := storedCourse(t, db, ctx, user, kind); !slices.Equal(got, want) {
					t.Errorf("%s: %v, want %v", kind, got, want)
				}
			}
		})
	}
}

// Runs at the same time fill a gap once, even if they name different seconds.
func TestPlatformCourseFromTwoRuns(t *testing.T) {
	user := newMonitoringDaysUser(t, &DB{Pool: testdb.Open(t)}, "Europe/Berlin")
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), user)
	const runs, minutes = 6, 300
	var wg sync.WaitGroup
	total := make([]int, runs)
	for run := range runs {
		var readings []string
		for m := range minutes {
			readings = append(readings, fmt.Sprintf("%02d:%02d:%02d 60", m/60, m%60, run))
		}
		samples := course(t, user, "pulse", readings...)
		wg.Go(func() {
			added, err := db.SupplementMonitoringSamples(ctx, user, samples)
			if err != nil {
				t.Error(err)
			}
			total[run] = added
		})
	}
	wg.Wait()
	sum := 0
	for _, n := range total {
		sum += n
	}
	if got := len(storedCourse(t, db, ctx, user, "pulse")); got != minutes || sum != minutes {
		t.Errorf("%d samples stored, %d reported, want %d", got, sum, minutes)
	}
}

// A day of compressed data: without a gap nothing is decompressed, with gaps only
// samples of the account in the chunks of that day, also with a generic plan as
// default of the session.
func TestPlatformCourseOnCompressedDays(t *testing.T) {
	testdb.ForEachPlanCacheMode(t, func(t *testing.T, mode string) {
		f := newCompressedFixture(t, t.Context(), testdb.CompressedFixtureOptions{HealthDays: 8})
		cfg := testdb.SmallPool(t, 1, mode).Config()
		accounts := dbaccount.NewSwitch(dbaccount.Strict)
		if err := accounts.Install(cfg); err != nil {
			t.Fatal(err)
		}
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		db := &DB{Pool: pool, Accounts: accounts}
		ctx := dbaccount.As(t.Context(), f.OwnerID)
		first := testdb.CompressedWindowDatabase.Start.Add(21 * 24 * time.Hour) // a pulse every three minutes
		const perDay = 480
		packed := func() int64 { return f.CompressedHealthRows(t, ctx, f.Pool, []string{f.OwnerID}) }

		for d := range 8 {
			var same, between []model.MonitoringSample
			for i := range perDay {
				at := first.AddDate(0, 0, d).Add(time.Duration(i) * 3 * time.Minute)
				same = append(same, model.MonitoringSample{UserID: f.OwnerID, TS: at.Add(20 * time.Second), HeartRate: new(int16(99))})
				between = append(between, model.MonitoringSample{UserID: f.OwnerID, TS: at.Add(time.Minute), HeartRate: new(int16(70))})
			}
			before := packed()
			if added, err := db.SupplementMonitoringSamples(ctx, f.OwnerID, same); err != nil || added != 0 {
				t.Fatalf("day %d without a gap: added %d, %v", d, added, err)
			}
			if got := packed(); got != before {
				t.Errorf("day %d without a gap: %d samples decompressed", d, before-got)
			}
			start := time.Now()
			if added, err := db.SupplementMonitoringSamples(ctx, f.OwnerID, slices.Concat(same, between)); err != nil || added != perDay {
				t.Fatalf("day %d with gaps: added %d, %v", d, added, err)
			}
			got := before - packed()
			t.Logf("day %d with gaps: %d samples decompressed, %v", d, got, time.Since(start).Round(time.Millisecond))
			if got > perDay {
				t.Errorf("day %d with gaps: %d samples decompressed, the day has %d", d, got, perDay)
			}
		}
		f.AssertForeignHealthCompressed(t, ctx, "supplement")

		// A value for a stored time goes into its sample, also in compressed data.
		f.Compress(t, ctx)
		battery := []model.MonitoringSample{{UserID: f.OwnerID, TS: first, BodyBattery: new(int16(80))}}
		if added, err := db.SupplementMonitoringSamples(ctx, f.OwnerID, battery); err != nil || added != 1 {
			t.Fatalf("added %d, %v", added, err)
		}
		stored, err := db.GetMonitoringSamples(ctx, f.OwnerID, first, first)
		if err != nil || len(stored) != 1 || stored[0].HeartRate == nil || *stored[0].HeartRate != 60 || stored[0].BodyBattery == nil || *stored[0].BodyBattery != 80 {
			t.Errorf("stored %+v, %v", stored, err)
		}
		f.AssertForeignHealthCompressed(t, ctx, "supplement of a stored time")
	})
}
