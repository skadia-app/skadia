package garminconnect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// account is one with a confirmed selection whose Garmin account has n
// activities. They began a day after each other and have the IDs 1 to n.
type account struct {
	t       *testing.T
	owner   *pgxpool.Pool
	user    string
	ctx     context.Context
	garmin  *garmintest.Server
	fetcher Fetcher
	// before runs before a recording is stored. An error keeps it from that.
	before func(id int64) error
	// after runs once the activity is stored.
	after func(id int64)
	// stands is an activity that stands for every recording already.
	stands string
	slept  []time.Duration
	total  int64
	done   int64
}

func (a *account) SetPhase(string)                   {}
func (a *account) SetTotal(n int64)                  { a.total = n }
func (a *account) SetProgress(n int64)               { a.done = n }
func (a *account) SetMessage(string, map[string]any) {}
func (a *account) BeginUnit(string, time.Duration)   {}
func (a *account) PauseDiskGuard(bool)               {}

// Import stores the recording without reading it.
func (a *account) Import(ctx context.Context, user string, r garmin.Recording) (string, bool, error) {
	if want := "recording " + strconv.FormatInt(r.ActivityID, 10); string(r.Data) != want || r.TypeKey != "cycling" {
		a.t.Errorf("got %q of type %q, want %q", r.Data, r.TypeKey, want)
	}
	if a.before != nil {
		if err := a.before(r.ActivityID); err != nil {
			return "", false, err
		}
	}
	if a.stands != "" {
		return a.stands, false, nil
	}
	start, id := ride.AddDate(0, 0, int(r.ActivityID)), uuid.NewString()
	tag, err := a.fetcher.DB.Pool.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, file_hash, garmin_activity_id, started_at, ended_at)
		VALUES ($1, $2, 'cycling', $3, $4, $5, $6)`, id, user, r.Name, r.ActivityID, start, start.Add(30*time.Minute))
	if a.after != nil {
		a.after(r.ActivityID)
	}
	return id, tag.RowsAffected() == 1, err
}

func newAccount(t *testing.T, n int) *account {
	t.Helper()
	pool, accounts := strict.Open(t)
	a := &account{t: t, owner: testdb.Open(t), user: uuid.NewString(), garmin: &garmintest.Server{}}
	a.exec(`INSERT INTO users (id, username, email, registration_source) VALUES ($1::uuid, 'fetch-' || $1, 'fetch-' || $1 || '@example.test', 'test')`, a.user)
	t.Cleanup(func() {
		if _, err := a.owner.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, a.user); err != nil {
			t.Errorf("clean up the account: %v", err)
		}
	})
	a.ctx = dbaccount.As(t.Context(), a.user)
	a.list(n)
	a.fetcher = Fetcher{
		DB: &database.DB{Pool: pool, Accounts: accounts}, Garmin: a.garmin.Client(t), Secrets: secretstoretest.Ring(1),
		Recordings: a,
		sleep: func(_ context.Context, d time.Duration) error {
			a.slept = append(a.slept, d.Round(time.Minute))
			a.exec(`UPDATE garmin_connections SET throttled_until = now() WHERE user_id = $1`, a.user) // the time has passed
			return nil
		},
	}
	sealed, err := a.fetcher.Secrets.Seal(secretstore.GarminKey(a.user), "key")
	if err == nil {
		err = a.fetcher.DB.CreateGarminConnection(a.ctx, a.user, database.GarminConnection{EncryptedKey: sealed, Since: ride.Truncate(24 * time.Hour)}, false)
	}
	if err != nil {
		t.Fatal(err)
	}
	a.choose(nil, nil)
	return a
}

func (a *account) list(n int) {
	var all []garminapi.Activity
	for id := range n {
		all = append(all, entry(int64(id+1), (id+1)*86400))
	}
	a.garmin.Set("key", all...)
}

func (a *account) exec(sql string, args ...any) {
	a.t.Helper()
	if _, err := a.owner.Exec(a.t.Context(), sql, args...); err != nil {
		a.t.Fatal(err)
	}
}

func (a *account) connection() *database.GarminConnection {
	a.t.Helper()
	c, err := a.fetcher.DB.GetGarminConnection(a.ctx, a.user)
	if err != nil {
		a.t.Fatal(err)
	}
	return c
}

func (a *account) choose(skip, load []int64) {
	a.t.Helper()
	c := a.connection()
	if _, err := a.fetcher.DB.ConfirmGarminSelection(a.ctx, a.user, c.ID, c.ListedSince(), skip, load); err != nil {
		a.t.Fatal(err)
	}
}

func (a *account) change(change func(*database.GarminConnection)) {
	a.t.Helper()
	if _, err := a.fetcher.DB.UpdateGarminConnection(a.ctx, a.user, func(c *database.GarminConnection) error { change(c); return nil }); err != nil {
		a.t.Fatal(err)
	}
}

func (a *account) remove(id int64) {
	a.t.Helper()
	var activity string
	if err := a.owner.QueryRow(a.t.Context(), `SELECT id FROM activities WHERE user_id = $1 AND garmin_activity_id = $2`, a.user, id).Scan(&activity); err != nil {
		a.t.Fatal(err)
	}
	if _, err := a.fetcher.DB.DeleteActivities(a.ctx, a.user, []string{activity}); err != nil {
		a.t.Fatal(err)
	}
}

// fetch compares the error and the files that were asked for.
func (a *account) fetch(step string, want error, loaded ...int64) {
	a.t.Helper()
	if err := a.fetcher.Fetch(a.ctx, a.user, a); !errors.Is(err, want) {
		a.t.Errorf("%s: %v, want %v", step, err, want)
	}
	if got := a.garmin.Loaded(); !slices.Equal(got, loaded) {
		a.t.Errorf("%s: loaded %v, want %v", step, got, loaded)
	}
}

// again makes the next fetch due, also of entries that failed.
func (a *account) again() {
	a.t.Helper()
	a.exec(`UPDATE garmin_connections SET next_fetch_at = now(), throttled_until = NULL WHERE user_id = $1`, a.user)
	a.exec(`UPDATE garmin_entries SET next_attempt_at = now() WHERE user_id = $1 AND next_attempt_at IS NOT NULL`, a.user)
}

// wantState compares the counts, the problem and when the next fetch is due,
// where -1 stands for never.
func (a *account) wantState(step string, counts database.GarminCounts, problem string, next time.Duration) {
	a.t.Helper()
	c := a.connection()
	if c.Counts == nil || *c.Counts != counts || c.Problem != problem {
		a.t.Errorf("%s: %+v, problem %q, want %+v, %q", step, c.Counts, c.Problem, counts, problem)
	}
	if next < 0 != (c.NextFetchAt == nil) || c.NextFetchAt != nil && (time.Until(*c.NextFetchAt)-next).Abs() > 30*time.Second {
		a.t.Errorf("%s: due %v, want in %v", step, c.NextFetchAt, next)
	}
}

// failures lists failed entries as "id reason attempts".
func (a *account) failures() (list []string) {
	a.t.Helper()
	failed, err := a.fetcher.DB.ListGarminFailures(a.ctx, a.user, time.Time{})
	if err != nil {
		a.t.Fatal(err)
	}
	for _, f := range failed {
		list = append(list, fmt.Sprintf("%d %s %d", f.GarminID, f.Reason, f.Attempts))
	}
	return list
}

// answer has Garmin answer requests for files of these entries with a status,
// and all others as usual. Without an entry it is the answer to everything.
func (a *account) answer(status int, wait string, ids ...int64) {
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		if len(ids) > 0 && !slices.Contains(ids, garmintest.FileID(r)) {
			return false
		}
		w.Header().Set("Retry-After", wait)
		w.WriteHeader(status)
		return true
	})
}

type counts = database.GarminCounts

func TestFetch(t *testing.T) {
	a := newAccount(t, 3)
	a.fetch("first", nil, 3, 2, 1)
	a.wantState("first", counts{Present: 3}, "", time.Hour)
	if c := a.connection(); c.NewActivities != 3 || c.FetchedAt == nil || a.total != 3 || a.done != 3 {
		t.Errorf("%d new, fetched at %v, %d of %d", c.NewActivities, c.FetchedAt, a.done, a.total)
	}
	a.fetch("not due", tasks.ErrNothingToDo)
	a.again()
	a.fetch("nothing new", tasks.ErrNothingToDo)
	a.wantState("nothing new", counts{Present: 3}, "", time.Hour)

	// Deleted here, and uploaded to Garmin long after it was recorded.
	a.remove(2)
	a.list(4)
	a.again()
	a.fetch("one new", nil, 4)
	a.wantState("one new", counts{Present: 3, Skipped: 1}, "", time.Hour)
	a.choose([]int64{4}, []int64{2})
	a.fetch("wanted after all", nil, 2)
	a.wantState("wanted after all", counts{Present: 4}, "", time.Hour)
}

func TestFetch_NotConfirmed(t *testing.T) {
	a := newAccount(t, 2)
	a.exec(`UPDATE garmin_connections SET selection_confirmed = false WHERE user_id = $1`, a.user)
	a.fetch("not confirmed", tasks.ErrNothingToDo)
	if a.garmin.Requests() != 0 {
		t.Error("asked Garmin")
	}
}

// What is wrong with one file does not hold up the others.
func TestFetch_BadFiles(t *testing.T) {
	a := newAccount(t, 10)
	a.garmin.SetFile(9, []byte("PK damaged"))
	a.garmin.SetFile(8, garmintest.Archive(nil))
	a.garmin.SetFile(7, garmintest.Archive(map[string]string{"a.fit": "one", "b.fit": "another"}))
	a.before = func(id int64) error {
		return map[int64]error{10: garminapi.ErrTooLarge, 5: importutil.ErrUnreadable, 4: importutil.ErrReadingTooLong}[id]
	}
	a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
		status, ok := map[int64]int{6: http.StatusNotFound, 3: http.StatusInternalServerError, 2: http.StatusForbidden}[garmintest.FileID(r)]
		if ok {
			w.WriteHeader(status)
		}
		return ok
	})
	a.fetch("first", nil, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1)
	a.wantState("first", counts{Present: 1, Failed: 9}, "", time.Hour)
	want := []string{"10 too_large 1", "9 unreadable 1", "8 no_file 1", "7 unreadable 1", "6 no_file 1", "5 unreadable 1", "4 slow 1", "3 unavailable 1", "2 denied 1"}
	if got := a.failures(); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	for range 3 {
		a.again()
		a.fetch("again", nil, 10, 9, 8, 7, 6, 5, 3, 2)
	}
	a.garmin.Refuse(nil)
	a.again()
	a.fetch("only what was not due to the file", nil, 3, 2)
	a.wantState("only what was not due to the file", counts{Present: 3, Failed: 7}, "", time.Hour)
}

// If everything fails, a fetch ends early and the next one waits longer.
func TestFetch_Disrupted(t *testing.T) {
	a := newAccount(t, 7)
	a.answer(http.StatusInternalServerError, "", 1, 2, 3, 4, 5, 6, 7)
	a.fetch("first", nil, 7, 6, 5)
	a.wantState("first", counts{Missing: 4, Failed: 3}, database.GarminProblemUnavailable, 5*time.Minute)
	a.exec(`UPDATE garmin_connections SET next_fetch_at = now() WHERE user_id = $1`, a.user)
	a.garmin.Refuse(nil)
	a.before = func(int64) error { return errors.New("disk full") }
	a.fetch("second", nil, 4, 3, 2)
	a.wantState("second", counts{Missing: 1, Failed: 6}, database.GarminProblemStorage, 10*time.Minute)
	a.before = nil
	a.again()
	a.fetch("over, first what was not tried yet", nil, 1, 7, 6, 5, 4, 3, 2)
	a.wantState("over", counts{Present: 7}, "", time.Hour)
	if got := a.failures(); len(got) > 0 {
		t.Errorf("still failed: %q", got)
	}

	a.again()
	a.answer(http.StatusServiceUnavailable, "")
	a.fetch("no list", tasks.ErrNothingToDo)
	a.wantState("no list", counts{Present: 7}, database.GarminProblemUnavailable, 5*time.Minute)
}

func TestFetch_Throttled(t *testing.T) {
	t.Run("for a short time", func(t *testing.T) {
		a := newAccount(t, 3)
		refused := false
		a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
			if refused || garmintest.FileID(r) != 2 {
				return false
			}
			refused = true
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		})
		a.fetch("waited", nil, 3, 2, 2, 1)
		a.wantState("waited", counts{Present: 3}, "", time.Hour)
		if !slices.Equal(a.slept, []time.Duration{2 * time.Minute}) {
			t.Errorf("waited %v", a.slept)
		}
	})
	t.Run("for long", func(t *testing.T) {
		a := newAccount(t, 3)
		a.change(func(c *database.GarminConnection) { c.IntervalMinutes = 0 })
		a.answer(http.StatusTooManyRequests, "3600", 2)
		a.fetch("ended", nil, 3, 2)
		a.wantState("ended", counts{Present: 1, Missing: 1, Failed: 1}, database.GarminProblemThrottled, 0)
		a.change(func(*database.GarminConnection) {})
		a.fetch("fetch now", tasks.ErrNothingToDo)
		if until := a.connection().ThrottledUntil; until == nil || time.Until(*until) < 59*time.Minute {
			t.Errorf("throttled until %v", until)
		}
		// The entry itself was the reason, so the next one gets its turn.
		a.exec(`UPDATE garmin_connections SET throttled_until = now() WHERE user_id = $1`, a.user)
		a.fetch("over", nil, 1)
		a.wantState("over", counts{Present: 2, Failed: 1}, "", time.Hour)
	})
	t.Run("by a request of the account meanwhile", func(t *testing.T) {
		a := newAccount(t, 2)
		a.before = func(int64) error {
			_, err := a.fetcher.DB.ThrottleGarmin(a.ctx, a.user, a.connection().ID, time.Hour)
			return err
		}
		a.fetch("ended", nil, 2)
		a.wantState("ended", counts{Present: 1, Missing: 1}, database.GarminProblemThrottled, 0)
	})
	t.Run("the list, without a time", func(t *testing.T) {
		a := newAccount(t, 1)
		a.answer(http.StatusTooManyRequests, "")
		for _, minutes := range []int{15, 30} {
			a.again()
			a.fetch("list", tasks.ErrNothingToDo)
			if until := a.connection().ThrottledUntil; until == nil || (time.Until(*until)-time.Duration(minutes)*time.Minute).Abs() > 30*time.Second {
				t.Errorf("throttled until %v, want %d minutes", until, minutes)
			}
		}
	})
}

// The account has the last word, also in the middle of a fetch.
func TestFetch_AccountActs(t *testing.T) {
	during := func(t *testing.T, n int, at int64, act func(a *account)) *account {
		a := newAccount(t, n)
		a.before = func(id int64) error {
			if id == at {
				a.before = nil
				act(a)
			}
			return nil
		}
		return a
	}
	t.Run("pauses and continues", func(t *testing.T) {
		a := during(t, 3, 3, func(a *account) { a.change(func(c *database.GarminConnection) { c.Paused = true }) })
		a.fetch("paused", nil, 3)
		a.again()
		a.fetch("still paused", tasks.ErrNothingToDo)
		a.change(func(c *database.GarminConnection) { c.Paused = false })
		a.fetch("continued", nil, 2, 1)
		a.wantState("continued", counts{Present: 3}, "", time.Hour)
	})
	t.Run("shortens the period", func(t *testing.T) {
		a := during(t, 3, 3, func(a *account) {
			a.change(func(c *database.GarminConnection) { c.ChangeSince(ride.AddDate(0, 0, 2).Truncate(24 * time.Hour)) })
		})
		a.fetch("later", nil, 3, 2)
		a.wantState("later", counts{Present: 2}, "", time.Hour)
	})
	t.Run("asks for an earlier period", func(t *testing.T) {
		a := during(t, 2, 2, func(a *account) { a.change(func(c *database.GarminConnection) { c.ChangeSince(time.Time{}) }) })
		a.list(2)
		a.garmin.Set("key", entry(2, 2*86400), entry(1, 86400), entry(9, -9*86400))
		a.fetch("the period before", nil, 2, 1)
		a.choose(nil, nil)
		a.fetch("confirmed", nil, 9)
	})
	t.Run("wants no regular fetches", func(t *testing.T) {
		a := during(t, 2, 2, func(a *account) { a.change(func(c *database.GarminConnection) { c.IntervalMinutes = 0 }) })
		a.fetch("only on request", nil, 2, 1)
		a.wantState("only on request", counts{Present: 2}, "", -1)
	})
	t.Run("leaves one out", func(t *testing.T) {
		a := during(t, 3, 3, func(a *account) { a.choose([]int64{2}, nil) })
		a.fetch("left out", nil, 3, 1)
		a.wantState("left out", counts{Present: 2, Skipped: 1}, "", time.Hour)
	})
	t.Run("deletes what is being imported", func(t *testing.T) {
		a := newAccount(t, 2)
		a.after = func(id int64) {
			if id == 2 {
				a.remove(2)
			}
		}
		a.fetch("deleted", nil, 2, 1)
		a.wantState("deleted", counts{Present: 1, Skipped: 1}, "", time.Hour)
		a.again()
		a.fetch("stays deleted", tasks.ErrNothingToDo)
	})
	t.Run("compares while something is imported", func(t *testing.T) {
		a := during(t, 3, 2, func(a *account) {
			found, err := a.fetcher.Compare(a.ctx, a.user)
			if err != nil || len(found.Failed) != 0 || len(found.Missing) != 2 || len(a.failures()) != 0 {
				t.Errorf("found %+v, %v, failed %q", found, err, a.failures())
			}
		})
		a.fetch("compared meanwhile", nil, 3, 2, 1)
		a.wantState("compared meanwhile", counts{Present: 3}, "", time.Hour)
	})
	t.Run("has only the file of it deleted", func(t *testing.T) {
		a := newAccount(t, 2)
		a.fetch("imported", nil, 2, 1)
		a.remove(2)
		a.choose(nil, []int64{2})
		a.before = func(int64) error { return importer.ErrDeletedRecording }
		a.fetch("deleted", nil, 2)
		a.wantState("deleted", counts{Present: 1, Skipped: 1}, "", time.Hour)
	})
	t.Run("connects again", func(t *testing.T) {
		var first string
		a := during(t, 3, 3, func(a *account) {
			c := a.connection()
			first = c.ID
			if err := errors.Join(a.fetcher.DB.DeleteGarminConnection(a.ctx, a.user), a.fetcher.DB.CreateGarminConnection(a.ctx, a.user, *c, false)); err != nil {
				t.Error(err)
			}
		})
		a.fetch("connected again", nil, 3)
		if c := a.connection(); c.ID == first || c.Counts != nil || c.NewActivities != 0 || c.Confirmed {
			t.Errorf("the fetch before changed it: %+v", c)
		}
		a.choose(nil, nil)
		a.fetch("selected", nil, 2, 1)
	})
	t.Run("is deactivated", func(t *testing.T) {
		a := during(t, 3, 3, func(a *account) { a.exec(`UPDATE users SET is_active = false WHERE id = $1`, a.user) })
		a.fetch("deactivated", nil, 3)
		a.exec(`UPDATE users SET is_active = true WHERE id = $1`, a.user)
		a.fetch("active again", nil, 2, 1)
	})
	t.Run("imports an archive", func(t *testing.T) {
		a := during(t, 3, 3, func(a *account) {
			a.exec(`INSERT INTO garmin_import_jobs (user_id, status, source_path, started_at) VALUES ($1, 'running', 'archive', now())`, a.user)
		})
		a.fetch("waits", nil, 3)
		a.wantState("waits", counts{Present: 1, Missing: 2}, database.GarminProblemOtherImport, 5*time.Minute)
		a.again()
		a.fetch("still waits", tasks.ErrNothingToDo)
		a.exec(`DELETE FROM garmin_import_jobs WHERE user_id = $1`, a.user)
		a.again()
		a.fetch("goes on", nil, 2, 1)
	})
}

// A fetch whose process ends goes on where it was.
func TestFetch_Ends(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cause   error
		problem string
		next    time.Duration
		then    []int64 // what counts as tried comes last
	}{
		{"server ends", tasks.ErrCauseShutdown, "", 0, []int64{2, 1}},
		{"cancelled", tasks.ErrCauseCancelled, "", time.Hour, []int64{1, 2}},
		{"took too long", tasks.ErrCauseTimeout, database.GarminProblemStorage, 5 * time.Minute, []int64{1, 2}},
		// Another run may have begun already, so nothing changes what it stored.
		{"no longer responsible", tasks.ErrCauseOwnershipLost, "", 5 * time.Minute, []int64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAccount(t, 3)
			outer := a.ctx
			ctx, cancel := context.WithCancelCause(outer)
			a.ctx = ctx
			a.before = func(id int64) error {
				if id == 2 {
					cancel(tc.cause)
					return ctx.Err()
				}
				return nil
			}
			a.fetch(tc.name, context.Canceled, 3, 2)
			a.ctx, a.before = outer, nil
			a.wantState(tc.name, counts{Present: 1, Missing: 2}, tc.problem, tc.next)
			if got := a.failures(); len(got) > 0 {
				t.Errorf("failed %q", got)
			}
			a.again()
			a.fetch("afterwards", nil, tc.then...)
			a.wantState("afterwards", counts{Present: 3}, "", time.Hour)
		})
	}
}

func TestFetch_RanLongEnough(t *testing.T) {
	a := newAccount(t, 3)
	a.fetcher.runs = 2 * time.Second
	a.before = func(int64) error { time.Sleep(2 * time.Second); return nil }
	a.fetch("first", nil, 3)
	a.wantState("first", counts{Present: 1, Missing: 2}, "", 0)
	a.fetcher.runs, a.before = 0, nil
	a.fetch("second", nil, 2, 1)
	if c := a.connection(); c.NewActivities != 3 {
		t.Errorf("%d new in both", c.NewActivities)
	}
}

func TestFetch_Key(t *testing.T) {
	t.Run("token expires", func(t *testing.T) {
		a := newAccount(t, 2)
		refused := false
		a.garmin.Refuse(func(w http.ResponseWriter, r *http.Request) bool {
			if refused || garmintest.FileID(r) != 1 {
				return false
			}
			refused = true
			w.WriteHeader(http.StatusUnauthorized)
			return true
		})
		a.fetch("another token", nil, 2, 1, 1)
		a.wantState("another token", counts{Present: 2}, "", time.Hour)
	})
	t.Run("revoked", func(t *testing.T) {
		a := newAccount(t, 1)
		a.answer(http.StatusUnauthorized, "")
		a.fetch("once", tasks.ErrNothingToDo)
		a.again()
		a.fetch("twice", tasks.ErrNothingToDo)
		c := a.connection()
		if !c.NeedsKey() || c.NextFetchAt != nil || c.Problem != database.GarminProblemKeyRejected {
			t.Errorf("%+v", c)
		}
		asked := a.garmin.Requests()
		a.again()
		a.fetch("needs another", tasks.ErrNothingToDo)
		if a.garmin.Requests() != asked {
			t.Error("asked Garmin with the key")
		}
		a.garmin.Refuse(nil)
		if _, err := a.fetcher.ReplaceKey(a.ctx, a.user, "key", nil); err != nil {
			t.Fatal(err)
		}
		a.fetch("another key", nil, 1)
	})
	t.Run("accepted again", func(t *testing.T) {
		a := newAccount(t, 1)
		a.answer(http.StatusUnauthorized, "")
		for range 2 {
			a.again()
			a.fetch("rejected", tasks.ErrNothingToDo)
		}
		a.garmin.Refuse(nil)
		found, err := a.fetcher.Compare(a.ctx, a.user)
		if err != nil || !found.Connection.FetchDue() {
			t.Fatalf("compared: %+v, %v", found, err)
		}
		a.wantState("compared", counts{Missing: 1}, "", 0)
		a.fetch("goes on", nil, 1)
	})
	t.Run("unreadable", func(t *testing.T) {
		a := newAccount(t, 1)
		for problem, secrets := range map[string]*secretstore.Ring{database.GarminProblemKeyUnreadable: secretstoretest.Ring(2), database.GarminProblemNoMasterKey: {}} {
			a.fetcher.Secrets = secrets
			a.again()
			a.fetch(problem, tasks.ErrNothingToDo)
			if c := a.connection(); c.Problem != problem {
				t.Errorf("problem %q, want %q", c.Problem, problem)
			}
		}
		if a.garmin.Requests() != 0 {
			t.Error("asked Garmin")
		}
	})
}

// Activities that were there before only get the ID of their entry.
func TestFetch_Present(t *testing.T) {
	a := newAccount(t, 2)
	store := func(title string, day int, garminID *int64) (id string) {
		start := ride.AddDate(0, 0, day)
		if err := a.owner.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, title, file_hash, garmin_activity_id, started_at, ended_at)
			VALUES ($1, 'running', $2, $2, $3, $4, $5) RETURNING id`, a.user, title, garminID, start, start.Add(30*time.Minute)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	store("upload", 1, new(int64(500)))
	store("unknown", 2, nil)
	a.fetch("present", tasks.ErrNothingToDo)
	a.wantState("present", counts{Present: 2}, "", time.Hour)
	rows, err := a.owner.Query(t.Context(), `SELECT title || ' ' || sport_type || ' ' || garmin_activity_id FROM activities WHERE user_id = $1 ORDER BY 1`, a.user)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"unknown running 2", "upload running 1"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}

// An entry whose import failed can settle itself. The next fetch is not due
// because of it then.
func TestFetch_FailedBefore(t *testing.T) {
	for name, settle := range map[string]func(a *account){
		"deleted at Garmin": func(a *account) { a.list(1) },
		"imported otherwise": func(a *account) {
			a.exec(`INSERT INTO activities (user_id, sport_type, file_hash, garmin_activity_id, started_at) VALUES ($1, 'cycling', 'archive', 2, $2)`, a.user, ride)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAccount(t, 2)
			a.answer(http.StatusNotFound, "", 2)
			a.fetch("failed", nil, 2, 1)
			settle(a)
			a.again()
			a.fetch("settled", tasks.ErrNothingToDo)
			c := a.connection()
			a.wantState("settled", counts{Present: c.Counts.Present}, "", time.Hour)
			if got := a.failures(); len(got) > 0 {
				t.Errorf("still failed: %q", got)
			}
		})
	}
}

// An activity whose first import broke off with another file stands for the
// entry, so the file is not loaded every time.
func TestFetch_WaitsForAnotherFile(t *testing.T) {
	a := newAccount(t, 1)
	a.stands = uuid.NewString()
	a.exec(`INSERT INTO activities (id, user_id, sport_type, file_hash, import_pending_hash, started_at) VALUES ($1, $2, 'cycling', 'other', 'other', $3)`, a.stands, a.user, ride)
	a.fetch("linked", nil, 1)
	a.wantState("linked", counts{Present: 1}, "", time.Hour)
	a.again()
	a.fetch("linked before", tasks.ErrNothingToDo)
	a.wantState("linked before", counts{Present: 1}, "", time.Hour)
}
