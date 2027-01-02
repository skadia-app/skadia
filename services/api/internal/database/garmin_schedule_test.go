package database

import (
	"testing"
	"time"
)

var garminNow = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

// wantNext compares when the next fetch is due, in minutes from garminNow. -1
// stands for never.
func wantNext(t *testing.T, step string, c *GarminConnection, minutes int) {
	t.Helper()
	got := -1
	if c.NextFetchAt != nil {
		got = int(c.NextFetchAt.Sub(garminNow) / time.Minute)
	}
	if got != minutes {
		t.Errorf("%s: due in %d minutes, want %d", step, got, minutes)
	}
}

func TestGarminWait(t *testing.T) {
	for _, tc := range []struct {
		stated time.Duration
		before int
		want   time.Duration
	}{
		{time.Second, 0, time.Minute},
		{2 * time.Minute, 7, 2 * time.Minute},
		{48 * time.Hour, 0, 24 * time.Hour},
		{0, 0, 15 * time.Minute},
		{0, 1, 30 * time.Minute},
		{0, 4, 4 * time.Hour},
		{0, 5, 6 * time.Hour},
		{0, 100, 6 * time.Hour},
	} {
		if got := GarminWait(tc.stated, tc.before); got != tc.want {
			t.Errorf("%v after %d: %v, want %v", tc.stated, tc.before, got, tc.want)
		}
	}
}

func TestGarminFetchEnds(t *testing.T) {
	started := garminNow.Add(-20 * time.Minute)
	for _, tc := range []struct {
		name     string
		end      GarminFetchEnd
		interval int
		missing  int
		retry    time.Duration
		want     int
	}{
		{name: "nothing missing", end: GarminFetchDone, interval: 60, want: 40},
		{name: "nothing missing and only on request", end: GarminFetchDone, want: -1},
		{name: "something missing", end: GarminFetchDone, interval: 1440, missing: 1},
		{name: "something missing and only on request", end: GarminFetchDone, missing: 1},
		{name: "a failed entry is due earlier", end: GarminFetchDone, interval: 360, retry: time.Hour, want: 60},
		{name: "a failed entry is due later", end: GarminFetchDone, interval: 60, retry: 6 * time.Hour, want: 40},
		{name: "a failed entry and only on request", end: GarminFetchDone, retry: 6 * time.Hour, want: 360},
		{name: "disrupted", end: GarminFetchDisrupted, interval: 60, missing: 300, want: 5},
		{name: "throttled", end: GarminFetchThrottled, missing: 1},
		{name: "server ends", end: GarminFetchShutdown, missing: 1},
		{name: "key rejected", end: GarminFetchKeyRejected, interval: 60, want: 10},
		{name: "key unreadable", end: GarminFetchKeyUnreadable, interval: 15, want: 60},
		{name: "another import", end: GarminFetchWaits, interval: 60, want: 5},
		{name: "cancelled", end: GarminFetchCancelled, interval: 60, missing: 1, want: 40},
		{name: "cancelled with a short interval", end: GarminFetchCancelled, interval: 15, missing: 1, want: 5},
		{name: "cancelled and only on request", end: GarminFetchCancelled, missing: 1, want: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &GarminConnection{Confirmed: true, IntervalMinutes: tc.interval, Counts: &GarminCounts{Missing: tc.missing}, NextFetchAt: &started, now: garminNow}
			c.begin()
			done := tc.end == GarminFetchDone
			var retry *time.Time
			if tc.retry > 0 {
				retry = new(garminNow.Add(tc.retry))
			}
			c.finish(tc.end, "problem", &GarminConnection{Activities: c.Activities, ActivitiesDone: done, now: started}, retry)
			wantNext(t, tc.name, c, tc.want)
			if (c.FetchedAt != nil) != done || c.Problem != "problem" {
				t.Errorf("fetched at %v, problem %q", c.FetchedAt, c.Problem)
			}
			if disrupted := tc.end == GarminFetchDisrupted; (c.failures == 1) != disrupted {
				t.Errorf("%d failures", c.failures)
			}
		})
	}
}

// Fetches that break off wait longer and longer, whether they say so or not.
func TestGarminFetchesBackOff(t *testing.T) {
	c := &GarminConnection{Confirmed: true, IntervalMinutes: 60, now: garminNow}
	for _, minutes := range []int{5, 10, 20, 40, 60, 60} {
		c.NextFetchAt = &garminNow
		c.begin()
		wantNext(t, "broken off", c, minutes)
		c.finish(GarminFetchDisrupted, GarminProblemUnavailable, c, nil)
		wantNext(t, "disrupted", c, minutes)
	}
	c.acted()
	if wantNext(t, "after an action", c, 0); c.Problem != "" {
		t.Errorf("problem %q", c.Problem)
	}
	c.begin()
	wantNext(t, "first again", c, 5)
	c.failures = 0 // a recording was imported
	c.finish(GarminFetchDisrupted, "", c, nil)
	wantNext(t, "disrupted after a recording", c, 5)
}

func TestGarminActions(t *testing.T) {
	c := &GarminConnection{Change: "old", Paused: true, now: garminNow}
	c.acted()
	if wantNext(t, "paused", c, -1); c.Change == "old" {
		t.Error("a running fetch goes on")
	}
	c.Paused = false
	c.acted()
	wantNext(t, "continued", c, 0)

	c.throttle(time.Hour)
	c.throttle(time.Minute)
	c.acted()
	if until := garminNow.Add(time.Hour); !c.ThrottledUntil.Equal(until) {
		t.Errorf("throttled until %v, want %v", c.ThrottledUntil, until)
	}

	c.toldKey, c.toldExpiry = true, true
	for _, needed := range []bool{false, true} {
		c.finish(GarminFetchKeyRejected, GarminProblemKeyRejected, &GarminConnection{Activities: true}, nil)
		if c.NeedsKey() != needed {
			t.Errorf("needs a key: %t, want %t", c.NeedsKey(), needed)
		}
	}
	wantNext(t, "key needed", c, -1)
	c.ReplaceKey("sealed", nil)
	c.acted()
	if wantNext(t, "another key", c, 0); c.NeedsKey() || c.toldKey || c.toldExpiry || c.EncryptedKey != "sealed" || !c.ThrottledUntil.Equal(garminNow.Add(time.Hour)) {
		t.Errorf("another key: %+v", c)
	}
}

// The number of new activities is that since everything was there. It stays until
// there is another new one.
func TestGarminNewActivities(t *testing.T) {
	for missing, want := range map[int]int{0: 1, 3: 8} {
		c := &GarminConnection{NewActivities: 7, Counts: &GarminCounts{Missing: missing}, now: garminNow}
		c.begin()
		c.settled(true, false)
		c.settled(false, false)
		if c.NewActivities != 7 {
			t.Errorf("%d missing: %d new without a new one", missing, c.NewActivities)
		}
		if c.settled(true, true); c.NewActivities != want {
			t.Errorf("%d missing: %d new, want %d", missing, c.NewActivities, want)
		}
	}
}
