package database

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// garminFetch is an account whose selection is confirmed.
type garminFetch struct {
	deletedFixture
	user string
	ctx  context.Context
	c    *GarminConnection
}

func (f deletedFixture) fetching() *garminFetch {
	f.t.Helper()
	g := &garminFetch{deletedFixture: f, user: f.account()}
	g.ctx = dbaccount.As(f.t.Context(), g.user)
	g.must(f.ConfirmGarminSelection(g.ctx, g.user, f.connect(g.user, garminDay).ID, garminDay, nil, nil))
	return g
}

func (g *garminFetch) must(c *GarminConnection, err error) {
	g.t.Helper()
	if err != nil {
		g.t.Fatal(err)
	}
	g.c = c
}

// act is an action of the account that does not end up in g.c, like one in
// another process.
func (g *garminFetch) act(change func(*GarminConnection)) {
	g.t.Helper()
	if _, err := g.UpdateGarminConnection(g.ctx, g.user, func(c *GarminConnection) error { change(c); return nil }); err != nil {
		g.t.Fatal(err)
	}
}

func (g *garminFetch) begin() {
	g.t.Helper()
	g.must(g.BeginGarminFetch(g.ctx, g.user))
}

func (g *garminFetch) finish(end GarminFetchEnd, problem string) bool {
	g.t.Helper()
	g.c.ActivitiesDone = end == GarminFetchDone
	current, err := g.FinishGarminFetch(g.ctx, g.user, g.c, end, problem)
	if err != nil {
		g.t.Fatal(err)
	}
	return current
}

// stored returns the connection as it is now.
func (g *garminFetch) stored() *GarminConnection {
	g.t.Helper()
	c, err := g.GetGarminConnection(g.ctx, g.user)
	if err != nil {
		g.t.Fatal(err)
	}
	return c
}

// wantDue checks when the next fetch is due, from now on. -1 stands for never.
func (g *garminFetch) wantDue(step string, want time.Duration) {
	g.t.Helper()
	next := g.stored().NextFetchAt
	if want < 0 != (next == nil) || next != nil && (time.Until(*next)-want).Abs() > 30*time.Second {
		g.t.Errorf("%s: due %v, want in %v", step, next, want)
	}
}

func (g *garminFetch) found(counts GarminCounts) {
	g.t.Helper()
	if _, err := g.SaveGarminFindings(g.ctx, g.user, GarminFindings{ConnectionID: g.c.ID, Since: g.c.Since, Change: g.c.Change, Counts: counts}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *garminFetch) attempt(id int64) time.Time {
	g.t.Helper()
	wanted, err := g.BeginGarminAttempt(g.ctx, g.user, g.c, id, deletedDay)
	if err != nil {
		g.t.Fatal(err)
	}
	return wanted
}

func (g *garminFetch) fail(id int64, fault GarminFaultOf) {
	g.t.Helper()
	g.attempt(id)
	if err := g.FailGarminAttempt(g.ctx, g.user, g.c, id, fault, GarminFailureNoFile); err != nil {
		g.t.Fatal(err)
	}
}

func (g *garminFetch) settle(i GarminImport) {
	g.t.Helper()
	if err := g.SettleGarminImport(g.ctx, g.user, g.c, i); err != nil {
		g.t.Fatal(err)
	}
}

// wantNotices compares the notices of the account, by key.
func (g *garminFetch) wantNotices(step string, want ...string) {
	g.t.Helper()
	rows, err := g.owner.Query(g.t.Context(), `SELECT data->>'key' FROM notifications WHERE user_id = $1 ORDER BY 1`, g.user)
	if err != nil {
		g.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if slices.Sort(want); err != nil || !slices.Equal(got, want) {
		g.t.Errorf("%s: notices %q (%v), want %q", step, got, err, want)
	}
}

// healthDue has only weights to fetch, at a time.
func healthDue(at string) string { return kindDue("weight", at) }

func kindDue(kind, at string) string {
	return `WITH c AS (UPDATE garmin_connections SET selection_confirmed = false WHERE user_id = $1)
		INSERT INTO garmin_health (user_id, kind, enabled, due_at) VALUES ($1, '` + kind + `', true, ` + at + `)`
}

func TestDueGarminConnections(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		want, users := map[string]bool{}, map[string]string{}
		for _, tc := range []struct {
			name, change string
			due          bool
		}{
			{"just connected", `UPDATE garmin_connections SET selection_confirmed = false WHERE user_id = $1`, false},
			{"confirmed", `SELECT $1::uuid`, true},
			{"waiting for an earlier period", `UPDATE garmin_connections SET earlier_since = since - 1 WHERE user_id = $1`, true},
			{"paused", `UPDATE garmin_connections SET paused = true WHERE user_id = $1`, false},
			{"key rejected once", `UPDATE garmin_connections SET key_rejections = 1 WHERE user_id = $1`, true},
			{"key needed", `UPDATE garmin_connections SET key_rejections = 2 WHERE user_id = $1`, false},
			{"throttled", `UPDATE garmin_connections SET throttled_until = now() + interval '1 minute' WHERE user_id = $1`, false},
			{"no longer throttled", `UPDATE garmin_connections SET throttled_until = now() - interval '1 minute' WHERE user_id = $1`, true},
			{"later", `UPDATE garmin_connections SET next_fetch_at = now() + interval '1 minute' WHERE user_id = $1`, false},
			{"only on request", `UPDATE garmin_connections SET next_fetch_at = NULL WHERE user_id = $1`, false},
			{"health values before the selection", healthDue("now()"), true},
			{"health values later", healthDue("now() + interval '1 minute'"), false},
			{"health values only on request", healthDue("NULL"), false},
			{"health values of a newer server", kindDue("unknown", "now()"), false},
			{"inactive account", `UPDATE users SET is_active = false WHERE id = $1`, false},
			{"deleted account", `UPDATE users SET deleted_at = now() WHERE id = $1`, false},
		} {
			user := f.fetching().user
			f.exec(tc.change, user)
			want[user], users[user] = tc.due, tc.name
		}
		visited := map[string]bool{}
		if err := f.ForEachDueGarminConnection(t.Context(), func(ctx context.Context, user string) error {
			if users[user] != "" {
				visited[user] = true
				_, err := f.BeginGarminFetch(ctx, user)
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for user, due := range want {
			if visited[user] != due {
				t.Errorf("%s: due %t, want %t", users[user], visited[user], due)
			}
			// What was due is reserved now.
			if _, err := f.BeginGarminFetch(dbaccount.As(t.Context(), user), user); !errors.Is(err, ErrGarminNotDue) {
				t.Errorf("%s: %v", users[user], err)
			}
		}
		unconnected := f.account()
		if _, err := f.BeginGarminFetch(dbaccount.As(t.Context(), unconnected), unconnected); !errors.Is(err, ErrGarminNotDue) {
			t.Errorf("without a connection: %v", err)
		}
	})
}

// A fetch goes on from what is stored, whatever happened to the one before.
func TestGarminFetchGoesOn(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		g := f.fetching()
		g.wantDue("selected", 0)
		g.begin()
		g.wantDue("begun", 5*time.Minute)
		g.found(GarminCounts{Present: 1, Missing: 3, Skipped: 2})
		ride := f.recording(g.user, "", "a", 0, 0)
		g.attempt(1)
		g.settle(GarminImport{GarminID: 1, ActivityID: ride, Created: true})
		g.fail(2, GarminFileFault)
		if c := g.stored(); *c.Counts != (GarminCounts{Present: 2, Missing: 1, Failed: 1, Skipped: 2}) || c.NewActivities != 1 {
			t.Errorf("counted %+v, %d new", c.Counts, c.NewActivities)
		}
		g.wantEntries("one imported", g.user, "1 "+ride, "2")

		// Broken off without a word. The next one goes on counting.
		f.exec(`UPDATE garmin_connections SET next_fetch_at = now() WHERE user_id = $1`, g.user)
		g.begin()
		g.wantNotices("broken off")
		if c := g.stored(); c.NewActivities != 1 || c.FetchedAt != nil {
			t.Errorf("%d new, fetched at %v", c.NewActivities, c.FetchedAt)
		}
		if !g.finish(GarminFetchDone, "") {
			t.Error("the connection did not change")
		}
		g.wantDue("something missing", 0)
		g.begin()
		g.found(GarminCounts{Present: 3, Failed: 1, Skipped: 2})
		g.finish(GarminFetchDone, "")
		g.wantDue("a failed entry is due", time.Hour)
		g.wantNotices("done", GarminNoticeDone)
		if c := g.stored(); c.FetchedAt == nil || c.Problem != "" {
			t.Errorf("fetched at %v, problem %q", c.FetchedAt, c.Problem)
		}
		f.exec(`UPDATE garmin_connections SET next_fetch_at = now() WHERE user_id = $1`, g.user)
		g.begin()
		g.found(GarminCounts{Present: 4})
		g.finish(GarminFetchDone, "")
		g.wantNotices("done again", GarminNoticeDone)
	})
}

// What the account does counts, also if a fetch ends after that.
func TestGarminActionDuringFetch(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		for _, tc := range []struct {
			name string
			act  func(g *garminFetch)
			want time.Duration
		}{
			{"fetch now", func(g *garminFetch) { g.act(func(*GarminConnection) {}) }, 0},
			{"another interval", func(g *garminFetch) { g.act(func(c *GarminConnection) { c.IntervalMinutes = 0 }) }, 0},
			{"another period", func(g *garminFetch) { g.act(func(c *GarminConnection) { c.ChangeSince(garminDay.AddDate(1, 0, 0)) }) }, 0},
			{"paused", func(g *garminFetch) { g.act(func(c *GarminConnection) { c.Paused = true }) }, 5 * time.Minute},
			{"tried again", func(g *garminFetch) {
				if _, err := f.RetryGarminFailures(g.ctx, g.user); err != nil {
					t.Fatal(err)
				}
			}, 0},
			{"connected again", func(g *garminFetch) {
				if err := f.DeleteGarminConnection(g.ctx, g.user); err != nil {
					t.Fatal(err)
				}
				f.connect(g.user, garminDay)
			}, 0},
		} {
			g := f.fetching()
			ride := f.recording(g.user, "", "a", 0, 0)
			g.begin()
			g.attempt(1)
			tc.act(g)
			if _, err := f.ThrottleGarmin(g.ctx, g.user, g.c.ID, time.Hour); err != nil {
				t.Fatal(err)
			}
			g.settle(GarminImport{GarminID: 1, ActivityID: ride, Created: true})
			if _, err := f.BeginGarminAttempt(g.ctx, g.user, g.c, 2, deletedDay); !errors.Is(err, ErrGarminOutdated) {
				t.Errorf("%s: next attempt: %v", tc.name, err)
			}
			if _, err := f.SaveGarminFindings(g.ctx, g.user, GarminFindings{ConnectionID: g.c.ID, Since: g.c.Since, Change: g.c.Change}); !errors.Is(err, ErrGarminOutdated) {
				t.Errorf("%s: findings: %v", tc.name, err)
			}
			if g.finish(GarminFetchKeyRejected, GarminProblemKeyRejected) {
				t.Errorf("%s: the connection did not change", tc.name)
			}
			g.wantDue(tc.name, tc.want)
			g.wantEntries(tc.name, g.user, "1 "+ride)
			c := g.stored()
			if c.Problem != "" || c.NewActivities != 0 || c.keyRejections != 0 {
				t.Errorf("%s: %+v", tc.name, c)
			}
			// Waiting is part of the connection that Garmin answered for.
			if (c.ThrottledUntil != nil) != (c.ID == g.c.ID) {
				t.Errorf("%s: throttled until %v", tc.name, c.ThrottledUntil)
			}
		}
	})
}

func TestGarminAttempts(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		g := f.fetching()
		g.found(GarminCounts{Missing: 4})
		want := func(step string, id int64, reason string, attempts int, next time.Duration) {
			t.Helper()
			list, err := f.ListGarminFailures(g.ctx, g.user, garminDay)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range list {
				if e.GarminID == id {
					if e.Reason != reason || e.Attempts != attempts || !e.StartDay.Equal(garminDay) || (next < 0) != (e.NextAttemptAt == nil) ||
						e.NextAttemptAt != nil && (time.Until(*e.NextAttemptAt)-next).Abs() > 30*time.Second {
						t.Errorf("%s: %+v, want %s, %d attempts, next in %v", step, e, reason, attempts, next)
					}
					return
				}
			}
			t.Errorf("%s: %d is not listed", step, id)
		}
		for i, next := range []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour, -1} {
			g.attempt(1)
			if list, err := f.ListGarminFailures(g.ctx, g.user, garminDay); err != nil || slices.ContainsFunc(list, func(e GarminFailure) bool { return e.GarminID == 1 }) {
				t.Errorf("listed while it runs: %+v, %v", list, err)
			}
			f.exec(`UPDATE garmin_connections SET next_fetch_at = now() WHERE user_id = $1`, g.user)
			g.begin()
			want("broken off", 1, GarminFailureInterrupted, i+1, next)
			g.fail(2, GarminFileFault)
			want("file", 2, GarminFailureNoFile, i+1, next)
			g.fail(3, GarminServiceFault)
			if next < 0 {
				next = 24 * time.Hour
			}
			want("service", 3, GarminFailureNoFile, i+1, next)
		}
		g.fail(4, GarminHopelessFile)
		want("hopeless", 4, GarminFailureNoFile, 1, -1)
		g.fail(3, GarminServiceFault)
		want("service for ever", 3, GarminFailureNoFile, 5, 24*time.Hour)
		if list, err := f.ListGarminFailures(g.ctx, g.user, garminDay.AddDate(0, 0, 1)); err != nil || len(list) != 0 {
			t.Errorf("later than all: %+v, %v", list, err)
		}

		// What did not fail because of the entry does not count.
		for _, id := range []int64{3, 5} {
			g.attempt(id)
			if err := f.ReturnGarminAttempt(g.ctx, g.user, g.c, id); err != nil {
				t.Fatal(err)
			}
		}
		want("returned", 3, GarminFailureInterrupted, 5, 0)
		g.wantEntries("returned", g.user, "1", "2", "3", "4")

		if _, err := f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, []int64{1}, []int64{2, 6}); err != nil {
			t.Fatal(err)
		}
		g.wantEntries("one left out, one tried again, one wanted", g.user, "3", "4", "6 wanted")
		g.c = g.stored()
		if wanted := g.attempt(6); wanted.IsZero() {
			t.Error("the wish is not returned")
		}
		if err := f.ReturnGarminAttempt(g.ctx, g.user, g.c, 6); err != nil {
			t.Fatal(err)
		}
		if _, err := f.BeginGarminAttempt(g.ctx, g.user, g.c, 1, deletedDay); !errors.Is(err, ErrGarminSkipped) {
			t.Errorf("left out: %v", err)
		}
		g.fail(6, GarminFileFault)
		g.must(f.RetryGarminFailures(g.ctx, g.user))
		g.wantEntries("tried again", g.user, "6 wanted")
		if list, err := f.ListGarminFailures(g.ctx, g.user, time.Time{}); err != nil || len(list) != 0 || g.c.Counts.Failed != 0 {
			t.Errorf("tried again: %+v, %+v, %v", list, g.c.Counts, err)
		}
		g.fail(7, GarminFileFault)
		g.fail(6, GarminFileFault)
		if err := f.DeleteGarminConnection(g.ctx, g.user); err != nil {
			t.Fatal(err)
		}
		g.wantEntries("disconnected", g.user)
	})
}

// A failed entry that the comparison no longer finds open is over, but only in
// the period of the list.
func TestGarminSettledAttempts(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		g := f.fetching()
		g.must(f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, nil, []int64{3}))
		for id := range int64(4) {
			g.fail(id+1, GarminFileFault)
		}
		f.exec(`UPDATE garmin_entries SET start_day = start_day - 1 WHERE user_id = $1 AND garmin_activity_id = 2`, g.user)
		g.must(f.SaveGarminFindings(g.ctx, g.user, GarminFindings{ConnectionID: g.c.ID, Since: garminDay, Change: g.c.Change, Settled: []int64{1, 2, 3}, Counts: GarminCounts{Failed: 1}}))
		g.wantEntries("settled", g.user, "2", "3 wanted", "4")
		list, err := f.ListGarminFailures(g.ctx, g.user, time.Time{})
		if err != nil || len(list) != 2 || list[0].GarminID != 4 || list[1].GarminID != 2 {
			t.Errorf("still failed: %+v, %v", list, err)
		}
	})
}

func TestGarminAttemptNeedsActiveAccount(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		g := f.fetching()
		f.exec(`UPDATE users SET is_active = false WHERE id = $1`, g.user)
		if _, err := f.BeginGarminAttempt(g.ctx, g.user, g.c, 1, deletedDay); !errors.Is(err, ErrGarminOutdated) {
			t.Errorf("got %v", err)
		}
		g.wantEntries("inactive", g.user)
	})
}

func TestSettleGarminImport(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		t.Run("deleted before it was linked", func(t *testing.T) {
			g := f.fetching()
			gone := f.recording(g.user, "", "a", 0, 0)
			g.attempt(1)
			f.remove(g.user, gone)
			g.settle(GarminImport{GarminID: 1, ActivityID: gone, Created: true})
			g.wantEntries("deleted", g.user)
			g.want("deleted", g.user, "a", "08:00-08:30", "#1")
		})
		t.Run("known as deleted by its file only", func(t *testing.T) {
			g := f.fetching()
			g.attempt(1)
			g.settle(GarminImport{GarminID: 1})
			g.wantEntries("not created", g.user)
			g.want("not created", g.user, "#1")
		})
		t.Run("chosen meanwhile", func(t *testing.T) {
			g := f.fetching()
			g.attempt(1)
			g.must(f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, []int64{1}, nil))
			g.must(f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, nil, []int64{1}))
			g.settle(GarminImport{GarminID: 1})
			g.wantEntries("chosen meanwhile", g.user, "1 wanted")
			g.want("chosen meanwhile", g.user)
			// The next fetch knows the wish, and now a deletion is the later decision.
			g.settle(GarminImport{GarminID: 1, WantedSince: g.attempt(1)})
			g.wantEntries("deleted after that", g.user)
			g.want("deleted after that", g.user, "#1")
		})
		t.Run("left out meanwhile", func(t *testing.T) {
			g := f.fetching()
			ride := f.recording(g.user, "", "a", 0, 0)
			g.attempt(1)
			g.must(f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, []int64{1}, nil))
			g.settle(GarminImport{GarminID: 1, ActivityID: ride, Created: true})
			g.wantEntries("there already", g.user, "1 "+ride)
			g.want("there already", g.user, "#1")
		})
		t.Run("fulfils a wish", func(t *testing.T) {
			g := f.fetching()
			f.remove(g.user, f.recording(g.user, "", "a", 1, 0), f.recording(g.user, "", "b", 2, 1))
			g.must(f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, nil, []int64{1}))
			wanted := g.attempt(1)
			again := f.recording(g.user, "", "a", 1, 0)
			g.settle(GarminImport{GarminID: 1, WantedSince: wanted, ActivityID: again, Created: true})
			g.wantEntries("wanted", g.user, "1 "+again)
			g.want("wanted", g.user, "b", "09:00-09:30", "#2")
		})
		t.Run("does not undo a later deletion", func(t *testing.T) {
			g := f.fetching()
			g.must(f.ConfirmGarminSelection(g.ctx, g.user, g.c.ID, garminDay, nil, []int64{1}))
			wanted := g.attempt(1)
			f.remove(g.user, f.recording(g.user, "", "a", 0, 0))
			again := f.recording(g.user, "", "a", 0, 0)
			g.settle(GarminImport{GarminID: 1, WantedSince: wanted, ActivityID: again})
			g.want("deleted later", g.user, "a", "08:00-08:30")
		})
	})
}

func TestGarminKeyRejected(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		g := f.fetching()
		reject := func(step string, want time.Duration) {
			t.Helper()
			f.exec(`UPDATE garmin_connections SET next_fetch_at = now() WHERE user_id = $1`, g.user)
			g.begin()
			g.finish(GarminFetchKeyRejected, GarminProblemKeyRejected)
			g.wantDue(step, want)
		}
		reject("first time", 10*time.Minute)
		// A list in between ends the count.
		g.found(GarminCounts{})
		reject("first time again", 10*time.Minute)
		g.wantNotices("once")
		reject("second time", -1)
		g.wantNotices("twice", GarminNoticeKeyNeeded)
		g.act(func(c *GarminConnection) { c.Paused = false })
		if _, err := f.BeginGarminFetch(g.ctx, g.user); !errors.Is(err, ErrGarminNotDue) {
			t.Errorf("without another key: %v", err)
		}
		g.act(func(c *GarminConnection) { c.ReplaceKey("another", nil) })
		reject("another key", 10*time.Minute)
		reject("another key again", -1)
		g.wantNotices("another key", GarminNoticeKeyNeeded, GarminNoticeKeyNeeded)
	})
}

func TestExpiringGarminKeys(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		for _, tc := range []struct {
			name, change string
			told         bool
		}{
			{"unknown", `SELECT $1::uuid`, false},
			{"in eight days", `UPDATE garmin_connections SET key_expires_on = CURRENT_DATE + 8 WHERE user_id = $1`, false},
			{"in seven days", `UPDATE garmin_connections SET key_expires_on = CURRENT_DATE + 7 WHERE user_id = $1`, true},
			{"today and paused", `UPDATE garmin_connections SET key_expires_on = CURRENT_DATE, paused = true, next_fetch_at = NULL WHERE user_id = $1`, true},
			{"expired", `UPDATE garmin_connections SET key_expires_on = CURRENT_DATE - 1 WHERE user_id = $1`, false},
			{"inactive account", `WITH u AS (UPDATE users SET is_active = false WHERE id = $1) UPDATE garmin_connections SET key_expires_on = CURRENT_DATE WHERE user_id = $1`, false},
		} {
			g := f.fetching()
			f.exec(tc.change, g.user)
			var want []string
			tell := func(step string) {
				t.Helper()
				if err := f.TellExpiringGarminKeys(t.Context()); err != nil {
					t.Fatal(err)
				}
				g.wantNotices(tc.name+", "+step, want...)
			}
			if tc.told {
				want = append(want, GarminNoticeKeyExpires)
			}
			tell("first")
			tell("again")
			if !tc.told {
				continue
			}
			g.act(func(c *GarminConnection) { c.IntervalMinutes = 15 })
			tell("another setting")
			g.act(func(c *GarminConnection) { c.KeyExpiresOn = new(time.Now().UTC().AddDate(0, 0, 3)) })
			want = append(want, GarminNoticeKeyExpires)
			tell("another day")
		}
	})
}

func TestStoreGarminIDs(t *testing.T) {
	withDeletedRecordings(t, func(t *testing.T, f deletedFixture) {
		user, other := f.account(), f.account()
		unknown, upload, right := f.recording(user, "", "a", 0, 0), f.recording(user, "", "b", 900, 1), f.recording(user, "", "c", 3, 2)
		leg := f.recording(user, right, "d", 0, 3)
		holder, twin := f.recording(user, "", "e", 5, 4), f.recording(user, "", "f", 0, 5)
		foreign := f.recording(other, "", "g", 0, 0)
		f.StoreGarminIDs(dbaccount.As(t.Context(), user), user, map[int64]string{1: unknown, 2: upload, 30: right, 4: leg, 5: twin, 6: foreign}, []int64{1, 2, 3, 4, 5, 6, 30})
		for id, want := range map[string]int64{unknown: 1, upload: 2, right: 3, leg: 0, holder: 5, twin: 0, foreign: 0} {
			var got int64
			if err := f.owner.QueryRow(t.Context(), `SELECT COALESCE(garmin_activity_id, 0) FROM activities WHERE id = $1`, id).Scan(&got); err != nil || got != want {
				t.Errorf("activity of %d has %d, %v", want, got, err)
			}
		}
	})
}
