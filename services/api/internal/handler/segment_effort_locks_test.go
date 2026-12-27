package handler

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// pauseAfterLock stops an operation once, right after its n-th statement that
// takes row or advisory locks. A statement repeated for many rows in a row
// counts once.
type pauseAfterLock struct {
	n               int
	last            string
	reached, resume chan struct{}
}

type lockingStatement struct{}

var lockingSQL = regexp.MustCompile(`(?i)\b(insert into|update|delete from|for (no key )?update|for (key )?share|pg_advisory_xact_lock|skadia_lock_privacy_zones)\b`)

// pausingPool stops operations on its connections as pause says. It serves all
// rounds, because the first statements on a new connection take much longer
// than the later ones.
type pausingPool struct {
	db    *database.DB
	pause *pauseAfterLock
}

func newPausingPool(t *testing.T) *pausingPool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	p := &pausingPool{}
	cfg.ConnConfig.Tracer = p
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	p.db = &database.DB{Pool: pool}
	return p
}

func (p *pausingPool) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if lockingSQL.MatchString(data.SQL) && data.SQL != p.pause.last {
		p.pause.last = data.SQL
		return context.WithValue(ctx, lockingStatement{}, true)
	}
	return ctx
}

func (p *pausingPool) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(lockingStatement{}) == nil {
		return
	}
	pause := p.pause
	if pause.n--; pause.n == 0 {
		close(pause.reached)
		<-pause.resume
	}
}

type segmentLockStep func(ctx context.Context, e *importedLiftEnv, db *database.DB) error

// runWhilePaused stops first after its n-th locking statement, runs second until
// it ends or waits for a lock, and lets first go on. Apart from the errors in
// expected, both have to succeed or to notice that the other one changed what
// they work on. It is false if first has fewer such statements.
func (p *pausingPool) runWhilePaused(t *testing.T, e *importedLiftEnv, first, second segmentLockStep, n int, expected []error) bool {
	t.Helper()
	pause := &pauseAfterLock{n: n, reached: make(chan struct{}), resume: make(chan struct{})}
	p.pause = pause
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	expected = append([]error{nil, database.ErrSegmentMatchOutdated}, expected...)
	check := func(which string, err error) {
		t.Helper()
		if !slices.ContainsFunc(expected, func(want error) bool { return errors.Is(err, want) }) {
			t.Errorf("pause after lock %d: the %s operation ended with %v", n, which, err)
		}
	}
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first(ctx, e, p.db) }()
	select {
	case err := <-firstDone:
		if err != nil {
			t.Errorf("the first operation alone ended with %v", err)
		}
		check("second", second(ctx, e, e.h.DB))
		return false
	case <-pause.reached:
	}
	go func() { secondDone <- second(ctx, e, e.h.DB) }()
	finished := false
	for waiting := false; !finished && !waiting; {
		select {
		case err := <-secondDone:
			check("second", err)
			finished = true
		case <-time.After(5 * time.Millisecond):
			if err := e.h.DB.Pool.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
				close(pause.resume)
				t.Fatalf("look for waiting sessions: %v", err)
			}
		}
	}
	close(pause.resume)
	check("first", <-firstDone)
	if !finished {
		check("second", <-secondDone)
	}
	return true
}

// Storing efforts never blocks for good against anything else that touches the
// activity, the segment or the efforts, wherever it is when the other operation
// starts. The other order needs no test: two operations can only block each
// other if one reaches a lock of the second while that waits for one of its own,
// and pausing one of them after each of its locks covers all these states.
func TestStoringEffortsDoesNotDeadlock(t *testing.T) {
	const claimed = "claimed"
	// The match itself takes no locks. It is stored directly, because a writer
	// would repeat a transaction ended by a deadlock.
	store := func(ctx context.Context, e *importedLiftEnv, db *database.DB, scope database.SegmentMatchScope, claim *database.SegmentRecalculationActivityClaim) error {
		match, err := matchSegments(ctx, db, scope)
		if err != nil || match == nil {
			return err
		}
		_, err = db.StoreSegmentMatch(ctx, scope, match, claim)
		return err
	}
	claimActivity := func(ctx context.Context, e *importedLiftEnv) (claim database.SegmentRecalculationActivityClaim, err error) {
		err = e.h.DB.Pool.QueryRow(ctx, `
			UPDATE segment_recalculation_run_activities ra
			SET status = 'running', claim_token = gen_random_uuid(), claimed_at = NOW(),
			    claimed_until = NOW() + INTERVAL '5 minutes', claimed_by = $2
			FROM segment_recalculation_runs r
			WHERE r.id = ra.run_id AND r.segment_id = $1
			RETURNING ra.run_id, r.segment_id, ra.activity_id, ra.user_id, ra.claim_token::text`, e.drawn, claimed).Scan(
			&claim.RunID, &claim.SegmentID, &claim.ActivityID, &claim.UserID, &claim.ClaimToken)
		return claim, err
	}
	writers := map[string]segmentLockStep{
		"import": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			return store(ctx, e, db, database.SegmentMatchScope{ActivityID: e.activityID, UserID: e.userID}, nil)
		},
		"run": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			claim, err := claimActivity(ctx, e)
			if err != nil {
				return err
			}
			scope := database.SegmentMatchScope{ActivityID: e.activityID, UserID: e.userID, SegmentIDs: []string{e.drawn}}
			return store(ctx, e, db, scope, &claim)
		},
	}
	changeSegment := func(change *model.SegmentVersionChange) segmentLockStep {
		return func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			segment, err := db.GetSegmentWithOptions(ctx, e.drawn, e.userID, false, database.GetSegmentOptions{IncludeState: true})
			if err != nil {
				return err
			}
			if segment == nil {
				return database.ErrSegmentNotFound
			}
			_, err = db.UpdateSegment(ctx, e.drawn, e.userID, false, &model.SegmentUpdate{
				State:         segment.State,
				Bidirectional: new(false),
				VersionChange: change,
			})
			return err
		}
	}
	comparable := true
	others := map[string]segmentLockStep{
		"change of the segment": changeSegment(&model.SegmentVersionChange{Kind: model.SegmentVersionChangeCorrection}),
		"new segment version": changeSegment(&model.SegmentVersionChange{
			Kind:         model.SegmentVersionChangeChangedSince,
			ValidFromDay: time.Now().UTC().Format(time.DateOnly),
			TimeZone:     "UTC",
			Comparable:   &comparable,
		}),
		"reverse the segment": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			segment, err := db.GetSegmentWithOptions(ctx, e.drawn, e.userID, false, database.GetSegmentOptions{IncludeState: true})
			if err != nil {
				return err
			}
			if segment == nil {
				return database.ErrSegmentNotFound
			}
			return db.ReverseSegment(ctx, e.drawn, e.userID, segment.State)
		},
		"deletion of the segment": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			return db.DeleteSegment(ctx, e.userID, e.drawn, false)
		},
		"new privacy zone": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			_, _, err := db.CreatePrivacyZone(ctx, e.userID, "Zone", 10, 20, 100, model.DefaultPrivacyZoneColor, "circle", nil)
			return err
		},
		"ranks": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			return db.UpdateSegmentEffortRanks(ctx, e.drawn)
		},
		"deletion of the activity": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			return db.DeleteActivity(ctx, e.userID, e.activityID)
		},
		"lift detection": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			return enrichment.ClearLifts(ctx, db, e.userID, e.activityID, enrichment.StreamEnrichmentSettings{})
		},
		"purge of the account": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			if _, err := e.h.DB.Pool.Exec(ctx, `UPDATE users SET deleted_at = NOW() WHERE id = $1`, e.userID); err != nil {
				return err
			}
			return db.DeleteUserData(ctx, e.userID, nil)
		},
		"new recording": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				return (&Handler{DB: db}).replaceStreamsAndTrackTx(ctx, tx, e.activityID, e.userID, &model.ActivityData{Streams: e.points(6 * time.Second)})
			})
		},
		"new track": func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
			_, err := db.RebuildActivityTrack(ctx, e.activityID)
			return err
		},
	}
	// Deleting the segments of an account also removes their runs. Runs on a
	// segment of another user stay, and the account goes on to them at its end.
	const guestPurge = "purge of the account of a guest"
	others[guestPurge] = others["purge of the account"]
	// Without the segment or the activity there is no claim either.
	gone := map[string][]error{}
	for _, name := range []string{"deletion of the segment", "deletion of the activity", "purge of the account", guestPurge} {
		gone[name] = []error{pgx.ErrNoRows, database.ErrSegmentValidation}
	}
	pool, pausing := fusionTestPool(t), newPausingPool(t)
	writers["new track"] = others["new track"]
	writers["claim"] = func(ctx context.Context, _ *importedLiftEnv, db *database.DB) error {
		_, err := db.ClaimNextSegmentRecalculationActivity(ctx, claimed, time.Minute)
		return err
	}
	writers["failure"] = func(ctx context.Context, e *importedLiftEnv, db *database.DB) error {
		claim, err := claimActivity(ctx, e)
		if err != nil {
			return err
		}
		return db.FailSegmentRecalculationActivity(ctx, claim)
	}
	// The other writers only take some of the locks.
	only := map[string][]string{
		"new track": {"deletion of the activity", "new recording"},
		"claim":     {"deletion of the segment", "deletion of the activity", "purge of the account", guestPurge},
		"failure":   {"deletion of the segment", "deletion of the activity", "purge of the account", guestPurge},
	}
	for writer, write := range writers {
		for name, other := range others {
			if names := only[writer]; names != nil && !slices.Contains(names, name) {
				continue
			}
			t.Run(writer+"/"+name, func(t *testing.T) {
				// Every round removes its segments at its end. Otherwise
				// the next one would match them too and take more locks.
				for n, paused := 1, true; paused; n++ {
					paused = t.Run(strconv.Itoa(n), func(t *testing.T) {
						e := newImportedLiftEnvIn(t, pool)
						e.exec(t, `UPDATE activities SET visibility = 'public' WHERE id = $1`, e.activityID)
						if name == guestPurge {
							e.exec(t, `UPDATE segments SET created_by = $2, visibility = 'public' WHERE id = $1`, e.drawn, insertTestUser(t, pool))
						}
						switch writer {
						case "claim":
							runID := e.queueRun(t, e.drawn)
							e.exec(t, `UPDATE segment_recalculation_runs SET created_at = '2000-01-01' WHERE id = $1`, runID)
						case "run", "failure":
							runID := e.queueRun(t, e.drawn)
							e.exec(t, `UPDATE segment_recalculation_runs SET status = 'running' WHERE id = $1`, runID)
						}
						paused = pausing.runWhilePaused(t, e, write, other, n, gone[name])
					}) && paused
				}
			})
		}
	}
}
