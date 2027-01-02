package database

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// importFixture is an account with an external access. Its program connections
// are strict, owner prepares and inspects.
type importFixture struct {
	t                    *testing.T
	ctx                  context.Context
	db, owner            *DB
	user, access, tag    string
	recording            *model.ActivityData
	accepted, recordings int
}

func newImportFixture(t *testing.T) *importFixture {
	t.Helper()
	owner, user := userTestDB(t)
	pool, accounts := strict.Open(t)
	ctx, cancel := context.WithTimeout(dbaccount.As(t.Context(), user), time.Minute)
	t.Cleanup(cancel)
	f := &importFixture{t: t, ctx: ctx, db: &DB{Pool: pool, Accounts: accounts}, owner: owner, user: user}
	tag, err := f.db.CreateTag(ctx, user, "Commute by ferry", "#336699", "#ffffff", false, nil, nil, "and", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.tag = tag.ID
	f.newAccess()
	f.newRecording()
	return f
}

func (f *importFixture) newAccess() {
	f.t.Helper()
	access, err := f.db.CreateExternalAccess(f.ctx, "Agent", []string{"activities"}, newAccessKey(f.user))
	if err != nil {
		f.t.Fatal(err)
	}
	f.access = access.ID
}

// newRecording makes the next entries stand for another recording.
func (f *importFixture) newRecording() {
	f.recordings++
	start := time.Date(2026, 5, f.recordings, 8, 0, 0, 0, time.UTC)
	hash := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s-%d", f.user, f.recordings)))
	f.recording = &model.ActivityData{SportType: "cycling", FileFormat: "fit", FileHash: hash, ImportPendingHash: hash,
		StartedAt: start, EndedAt: start.Add(time.Hour), ElapsedTimeS: 3600, Title: "Evening ride"}
}

// accept stores a new entry for the recording, as a tool does.
func (f *importFixture) accept() (origin string) {
	f.t.Helper()
	f.accepted++
	f.offer(fmt.Sprint(f.accepted), ImportWaiting)
	if err := f.owner.Pool.QueryRow(f.t.Context(), `SELECT id FROM agent_import_origins WHERE user_id = $1 AND external_id = $2`, f.user, fmt.Sprint(f.accepted)).Scan(&origin); err != nil {
		f.t.Fatal(err)
	}
	return origin
}

// file hands over a file with the hash of the recording.
func (f *importFixture) file() string {
	f.t.Helper()
	id, err := f.db.StoreAgentFile(f.ctx, f.user, f.access, nil, AgentFile{Hash: f.recording.FileHash, Format: "fit", Content: []byte("content")})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// offer hands over the recording as an entry and expects its state.
func (f *importFixture) offer(externalID string, want ImportState) ImportAcceptance {
	f.t.Helper()
	entry := ImportEntry{ExternalID: externalID, FileID: f.file(), Details: ImportDetails{Title: "Evening ride", TagIDs: []string{f.tag}}}
	var got []ImportAcceptance
	if err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) (err error) {
		got, err = AcceptRecordingsTx(f.ctx, tx, f.user, f.access, "logbook", []ImportEntry{entry})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	if got[0].Err != nil || got[0].State != want {
		f.t.Fatalf("entry %s = %+v, want %s", externalID, got[0], want)
	}
	return got[0]
}

func (f *importFixture) begin(origin string) *ImportAttempt {
	f.t.Helper()
	run, err := f.db.BeginImportRun(f.ctx, f.user)
	if err != nil || run == nil {
		f.t.Fatalf("run = %v, %v", run, err)
	}
	defer run.End()
	step, err := run.Decide(f.ctx, origin, nil, true)
	if err != nil || step.Attempt == nil {
		f.t.Fatalf("step = %+v, %v", step, err)
	}
	return step.Attempt
}

// create creates the activity of an attempt with its title and tags. inserted
// runs in the transaction, after the activity is there.
func (f *importFixture) create(attempt *ImportAttempt, inserted func()) error {
	data := *f.recording
	return f.db.CreateImportTarget(f.ctx, f.user, attempt, nil, func(tx pgx.Tx) (string, error) {
		if err := LockUserTagAutomationLifecycleTx(f.ctx, tx, f.user); err != nil {
			return "", err
		}
		tags, err := LockImportedTagsTx(f.ctx, tx, f.user, attempt.Details.TagIDs)
		if err != nil {
			return "", err
		}
		activity, err := f.db.InsertActivityTx(f.ctx, tx, f.user, &data)
		if err != nil {
			return "", err
		}
		if inserted != nil {
			inserted()
		}
		return activity.ID, AddImportedTagsTx(f.ctx, tx, f.user, activity.ID, tags)
	})
}

// waitBlocked waits until n sessions of the database wait for a lock.
func (f *importFixture) waitBlocked(n int) {
	f.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var blocked int
		if err := f.owner.Pool.QueryRow(f.t.Context(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&blocked); err != nil {
			f.t.Fatal(err)
		}
		if blocked >= n {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%d sessions wait, want %d", blocked, n)
		}
	}
}

func (f *importFixture) background(call func() error) func() error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return func() error { return <-done }
}

// state is what the account has of the recording: activities, linked origins,
// tags on them.
func (f *importFixture) state() (s [3]int) {
	f.t.Helper()
	if err := f.owner.Pool.QueryRow(f.t.Context(), `SELECT
		(SELECT count(*) FROM activities WHERE user_id = $1 AND file_hash = $2),
		(SELECT count(*) FROM agent_import_origins o WHERE user_id = $1 AND o.file_hash = $2 AND target_own AND EXISTS (SELECT 1 FROM activities a WHERE a.id = o.target_id)),
		(SELECT count(*) FROM activity_tags l JOIN activities a ON a.id = l.activity_id WHERE a.user_id = $1 AND a.file_hash = $2 AND l.tag_id = $3)`,
		f.user, f.recording.FileHash, f.tag).Scan(&s[0], &s[1], &s[2]); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func sqlState(err error) string {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Code
	}
	return ""
}

// Creating an activity, another import of the same file and the end of the access
// wait for each other in every order without a circle.
func TestImportTargetNextToSameFileAndEndOfAccess(t *testing.T) {
	f := newImportFixture(t)
	otherImport := func() error {
		data := *f.recording
		_, err := f.db.InsertActivity(f.ctx, f.user, &data)
		return err
	}
	endAccess := func() error {
		_, err := f.db.EndExternalAccess(f.ctx, f.user, f.access)
		return err
	}
	t.Run("the import is first", func(t *testing.T) {
		var other, end func() error
		err := f.create(f.begin(f.accept()), func() {
			other = f.background(otherImport)
			f.waitBlocked(1)
			end = f.background(endAccess)
			f.waitBlocked(2)
		})
		if err != nil || sqlState(other()) != "23505" || end() != nil {
			t.Fatalf("created = %v", err)
		}
		if got := f.state(); got != [3]int{1, 1, 1} {
			t.Fatalf("state = %v", got)
		}
	})
	f.newAccess()
	f.newRecording()
	t.Run("the other import is first", func(t *testing.T) {
		attempt := f.begin(f.accept())
		var created, end func() error
		err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
			data := *f.recording
			if _, err := f.db.InsertActivityTx(f.ctx, tx, f.user, &data); err != nil {
				return err
			}
			created = f.background(func() error { return f.create(attempt, nil) })
			f.waitBlocked(1)
			end = f.background(endAccess)
			f.waitBlocked(2)
			return nil
		})
		if err != nil || sqlState(created()) != "23505" || end() != nil {
			t.Fatalf("other import = %v", err)
		}
		if got := f.state(); got != [3]int{1, 0, 0} {
			t.Fatalf("state = %v", got)
		}
	})
	f.newAccess()
	f.newRecording()
	t.Run("the end of the access is first", func(t *testing.T) {
		attempt := f.begin(f.accept())
		var created, other func() error
		err := f.db.changeExternalAccess(f.ctx, f.user, f.access, func(tx pgx.Tx, _ string) error {
			created = f.background(func() error { return f.create(attempt, nil) })
			f.waitBlocked(1)
			other = f.background(otherImport)
			f.waitBlocked(2)
			if err := f.db.RevokeAccessAPIKeyTx(f.ctx, tx, f.user, f.access, f.user); err != nil {
				return err
			}
			_, err := tx.Exec(f.ctx, `DELETE FROM agent_accesses WHERE id = $1 AND user_id = $2`, f.access, f.user)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := created(); !errors.Is(err, ErrImportAccessEnded) {
			t.Fatalf("created = %v", err)
		}
		if err := other(); err != nil {
			t.Fatalf("other import = %v", err)
		}
		if got := f.state(); got != [3]int{1, 0, 0} {
			t.Fatalf("state = %v", got)
		}
	})
	t.Run("at the same time", func(t *testing.T) {
		for range 40 {
			f.newAccess()
			f.newRecording()
			attempt := f.begin(f.accept())
			errs := together(func() error { return f.create(attempt, nil) }, otherImport, endAccess,
				func() error {
					_, err := f.db.ReplaceExternalAccessKey(f.ctx, f.access, newAccessKey(f.user))
					return err
				})
			for i, err := range errs {
				if err != nil && sqlState(err) != "23505" && !errors.Is(err, ErrImportAccessEnded) && !errors.Is(err, ErrAccessNotFound) {
					t.Fatalf("call %d: %v", i, err)
				}
			}
			got := f.state()
			if want := [3]int{1, 0, 0}; errs[0] == nil {
				want = [3]int{1, 1, 1}
				if got != want {
					t.Fatalf("state = %v, want %v", got, want)
				}
			} else if got != want {
				t.Fatalf("state = %v, want %v: %v", got, want, errs)
			}
		}
	})
	// The order that was considered and left: it meets the other import in a circle.
	t.Run("account first", func(t *testing.T) {
		f.newRecording()
		var other func() error
		err := f.db.WithUserTx(f.ctx, f.user, func(tx pgx.Tx) error {
			if err := lockAccessAccountTx(f.ctx, tx, f.user); err != nil {
				return err
			}
			other = f.background(otherImport)
			f.waitBlocked(1)
			data := *f.recording
			_, err := f.db.InsertActivityTx(f.ctx, tx, f.user, &data)
			return err
		})
		if states := [2]string{sqlState(err), sqlState(other())}; states != [2]string{"40P01", ""} && states != [2]string{"", "40P01"} {
			t.Fatalf("states = %v, want one deadlock", states)
		}
	})
}

// The purge of an account and its imports exclude each other.
func TestImportsNextToPurge(t *testing.T) {
	f := newImportFixture(t)
	key, err := userPurgeLockKey(f.ctx, f.owner.Pool, f.user)
	if err != nil {
		t.Fatal(err)
	}
	purge := func() *dbutil.SessionLock {
		t.Helper()
		lock, err := dbutil.TrySessionLock(t.Context(), f.owner.Pool, key, "purge")
		if err != nil {
			t.Fatal(err)
		}
		return lock
	}
	run, err := f.db.BeginImportRun(f.ctx, f.user)
	if err != nil || run == nil {
		t.Fatal(run, err)
	}
	if lock := purge(); lock != nil {
		lock.Unlock()
		t.Error("the purge began during a run")
	}
	run.End()
	if err := f.db.withImportOrigins(f.ctx, f.user, func(pgx.Tx) error {
		if lock := purge(); lock != nil {
			lock.Unlock()
			t.Error("the purge began during a change")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lock := purge()
	if lock == nil {
		t.Fatal("the purge cannot begin")
	}
	defer lock.Unlock()
	if run, err := f.db.BeginImportRun(f.ctx, f.user); run != nil || err != nil {
		t.Errorf("run during the purge: %v, %v", run, err)
	}
	if _, err := f.db.StoreAgentFile(f.ctx, f.user, f.access, nil, AgentFile{Hash: f.recording.FileHash, Format: "fit", Content: []byte("x")}); !errors.Is(err, ErrImportAccessEnded) {
		t.Errorf("file during the purge: %v", err)
	}
}

// An attempt that was given up and goes on after the entry was accepted again
// changes nothing.
func TestAbandonedImportAttemptChangesNothing(t *testing.T) {
	f := newImportFixture(t)
	origin := f.accept()
	old := f.begin(origin)
	row := func() (s string) {
		if err := f.owner.Pool.QueryRow(t.Context(), `SELECT row(target_id, target_own, attempts, attempt_id, end_reason, file_hash, details)::text
			FROM agent_import_origins WHERE id = $1`, origin).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	oldCalls := map[string]func() error{
		"create": func() error { return f.create(old, nil) },
		"end": func() error {
			return f.db.EndImportAttempt(f.ctx, f.user, old, ImportOutcome{Reason: ImportFailed})
		},
	}
	check := func(stage string) {
		t.Helper()
		for name, call := range oldCalls {
			before := row()
			if err := call(); !errors.Is(err, ErrImportAttemptOver) {
				t.Errorf("%s: %s by the old attempt = %v", stage, name, err)
			}
			if after := row(); after != before {
				t.Errorf("%s: %s by the old attempt changed %s to %s", stage, name, before, after)
			}
		}
		if got := f.state(); got[0] != got[1] || got[0] > 1 {
			t.Errorf("%s: state = %v", stage, got)
		}
	}

	second := f.begin(origin) // ends the old one as given up
	check("while the second attempt runs")
	if err := f.db.EndImportAttempt(f.ctx, f.user, second, ImportOutcome{Reason: ImportFailed}); err != nil {
		t.Fatal(err)
	}
	check("after the entry failed")

	// Accepted again with another file, from the beginning.
	f.newRecording()
	f.offer("1", ImportWaiting)
	check("after it was accepted again")
	again := f.begin(origin)
	check("while the new attempt runs")

	// The old one wakes up while the new one creates the activity, and waits for it.
	var late func() error
	if err := f.create(again, func() {
		late = f.background(func() error { return f.create(old, nil) })
		f.waitBlocked(1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := late(); !errors.Is(err, ErrImportAttemptOver) {
		t.Errorf("late create = %v", err)
	}
	check("after the activity was created")
	if _, err := uuid.Parse(again.TargetID); err != nil {
		t.Error(err)
	}
}
