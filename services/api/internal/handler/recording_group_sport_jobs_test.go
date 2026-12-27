package handler

import (
	"context"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func runRecordingSports(t *testing.T, h *Handler, user string) {
	t.Helper()
	ctx := t.Context()
	kinds := []string{database.JobTypeRecordingGroupSports}
	const worker = "group-sports"
	job, err := h.DB.ClaimUserLeaseJob(ctx, worker, user, kinds, time.Minute)
	if err != nil || job == nil {
		t.Fatalf("claim comparison: %v, %v", job, err)
	}
	if second, err := h.DB.ClaimUserLeaseJob(ctx, "another-worker", user, kinds, time.Minute); err != nil || second != nil {
		t.Fatalf("second claim: %v, %v", second, err)
	}
	if err := leaseJobHandlers[job.JobType](ctx, h, job, worker, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestRecordingSportJobDoesNotBlockLaterGroups(t *testing.T) {
	e := newFUEnv(t)
	db := e.h.DB
	// An older archive can contain a sport that the activity constraint
	// rejects. Only these three groups should be attempted and backed off.
	e.exec(`WITH groups AS (
		INSERT INTO recording_groups(user_id,sport_choice,sport_type)
		SELECT $1, CASE WHEN n<=3 THEN 'chosen' ELSE 'auto' END,
			CASE WHEN n<=3 THEN 'obsolete_sport' END FROM generate_series(1,103) n
		RETURNING id
	), pairs AS (
		SELECT g.id,gene.activity_id FROM groups g CROSS JOIN LATERAL
		  (SELECT gen_random_uuid() AS activity_id FROM generate_series(1,2) WHERE g.id IS NOT NULL) gene
	), recordings AS (
		INSERT INTO activities(id,user_id,sport_type,started_at)
		SELECT activity_id,$1,'cycling',now() FROM pairs RETURNING id
	)
	INSERT INTO recording_group_members(group_id,activity_id)
	SELECT p.id,r.id FROM pairs p JOIN recordings r ON r.id=p.activity_id`, e.userID)
	e.exec(`UPDATE recording_group_members m SET sport_sync='open' FROM recording_groups g
		WHERE m.group_id=g.id AND g.user_id=$1 AND g.sport_choice='auto'`, e.userID)
	if n, err := db.CountRecordingSportGroups(e.ctx, e.userID); err != nil || n != 3 {
		t.Fatalf("due: %d %v", n, err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		a, b := e.source(nil), e.source(nil)
		e.exec(`UPDATE activities SET sport_type='unknown' WHERE id=$1`, a)
		if _, err := db.CreateRecordingGroup(e.ctx, e.userID, []string{a, b}, a, ""); err != nil {
			t.Fatal(err)
		}
		runRecordingSports(t, e.h, e.userID)
		if e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND sport_type='running'`, a) != 1 {
			t.Fatal("new recording starved")
		}
		if n := e.srCount(`SELECT count(*) FROM recording_groups WHERE user_id=$1 AND sport_attempts=$2
			AND sport_retry_at>now()+($2::integer*60-15)*interval '1 second'`, e.userID, attempt); n != 3 {
			t.Fatalf("attempt %d: %d groups deferred", attempt, n)
		}
		if n, err := db.CountRecordingSportGroups(e.ctx, e.userID); err != nil || n != 0 {
			t.Fatalf("retry too soon: %d %v", n, err)
		}
		e.exec(`UPDATE recording_groups SET sport_retry_at=now() WHERE user_id=$1 AND sport_attempts>0`, e.userID)
	}
}

func TestRecordingSportJobAfterCommit(t *testing.T) {
	e := newFUEnv(t)
	a, b := e.source(fuPositions()), e.source(nil)
	e.exec(`UPDATE activities SET sport_type='unknown' WHERE id=$1`, a)
	if err := e.h.DB.EnsureActivityTrack(e.ctx, a); err != nil {
		t.Fatal(err)
	}
	g, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	e.srPoison(a)
	// Stop immediately after the group transaction, without the job's
	// wake-up or the stream request. A fresh worker has just the durable row.
	if err := e.h.DB.ReconcileRecordingSports(e.ctx, e.userID, g.ID); err != nil {
		t.Fatal(err)
	}
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id=$1`, e.userID)
	runSportChanges(t, e.h, e.userID)
	if e.srCount(`SELECT count(*) FROM best_efforts WHERE activity_id=$1`, a) == 0 ||
		e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND computed_tss>0`, a) == 0 ||
		e.srCount(`SELECT count(*) FROM heatmap_lines WHERE activity_id=$1 AND sport_type='running'`, a) == 0 ||
		e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1`, a) != 0 {
		t.Fatalf("incomplete refresh: %+v", e.state(a))
	}
}

func TestRecordingSportJobMovingTime(t *testing.T) {
	for _, tc := range []struct{ name, initial string }{
		{"automatic refinement", "unknown"}, {"joining a chosen group", "walking"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSportFlowFixture(t)
			ctx := t.Context()
			db := f.h.DB
			id := f.activity(t, buildReprocessSportTestGPX(tc.initial), sportFlowActivity{sportType: tc.initial, parsedSportType: tc.initial})
			f.reprocess(t, id, "streams", "metrics")
			check := func(want int) {
				t.Helper()
				var seconds int
				if err := f.pool.QueryRow(ctx, `SELECT moving_time_s FROM activities WHERE id=$1`, id).Scan(&seconds); err != nil || seconds != want {
					t.Fatalf("moving time=%d, want %d: %v", seconds, want, err)
				}
			}
			check(1200)
			peer := insertMinimalActivity(t, db, f.userID)
			if tc.initial == "walking" {
				other := insertMinimalActivity(t, db, f.userID)
				g, err := db.CreateRecordingGroup(ctx, f.userID, []string{peer, other}, peer, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.SetRecordingGroupSportType(ctx, f.userID, g.ID, database.RecordingGroupSportTuple{SportType: "running"}); err != nil {
					t.Fatal(err)
				}
				if _, err := db.JoinRecordingGroup(ctx, f.userID, g.ID, id); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET sport_type='running' WHERE id=$1`, peer); err != nil {
					t.Fatal(err)
				}
				if _, err := db.CreateRecordingGroup(ctx, f.userID, []string{id, peer}, id, ""); err != nil {
					t.Fatal(err)
				}
			}
			runRecordingSports(t, f.h, f.userID)
			runSportChanges(t, f.h, f.userID)
			check(600)
			f.reprocess(t, id, "sport_type", "metrics")
			act, err := db.GetActivity(ctx, id)
			if err != nil || act.SportType != "running" || !act.SportTypeIsManual {
				t.Fatalf("lost sport after reprocessing: %v", err)
			}
		})
	}
}

func TestRecordingSportJobSweepAndRestore(t *testing.T) {
	e := newFUEnv(t)
	db := e.h.DB
	a, b := e.source(nil), e.source(nil)
	e.exec(`UPDATE activities SET sport_type='unknown' WHERE id=$1`, a)
	if _, err := db.CreateRecordingGroup(e.ctx, e.userID, []string{a, b}, a, ""); err != nil {
		t.Fatal(err)
	}
	release, err := db.HoldWorkshopRestore(e.ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	func() { defer release(); runRecordingSports(t, e.h, e.userID) }()
	if n, err := db.CountRecordingSportGroups(e.ctx, e.userID); err != nil || n != 1 {
		t.Fatalf("restore consumed work: %d %v", n, err)
	}
	if _, err := db.EnsureRecordingSportJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	runRecordingSports(t, e.h, e.userID)
	if n, err := db.CountRecordingSportGroups(e.ctx, e.userID); err != nil || n != 0 {
		t.Fatalf("sweep missed work: %d %v", n, err)
	}
	if e.srCount(`SELECT count(*) FROM recording_groups WHERE user_id=$1 AND sport_attempts<>0`, e.userID) != 0 {
		t.Fatal("restore counted as failure")
	}
}

func TestRecordingSportJobRestoreAtCommit(t *testing.T) {
	e := newFUEnv(t)
	a, b := e.source(nil), e.source(nil)
	e.exec(`UPDATE activities SET sport_type='unknown' WHERE id=$1`, a)
	g, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	var release func()
	db := &database.DB{Pool: hookedTestPool(t, queryHook{text: "SET CONSTRAINTS ALL IMMEDIATE", onEnd: func() {
		var err error
		release, err = e.h.DB.HoldWorkshopRestore(e.ctx, e.userID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}})}
	if err := db.ReconcileRecordingSports(e.ctx, e.userID, g.ID); !database.IsRecordingGroupBusy(err) || release == nil {
		t.Fatalf("restore at commit: %v", err)
	}
	if e.srCount(`SELECT count(*) FROM activities a JOIN recording_group_members m ON a.id=m.activity_id
		WHERE a.id=$1 AND a.sport_type='unknown' AND m.sport_sync='new' AND NOT m.sport_from_rule
		AND NOT EXISTS (SELECT FROM activity_sport_changes WHERE activity_id=a.id)`, a) != 1 {
		t.Fatal("restore did not roll back comparison")
	}
}

func TestRecordingSportJobConcurrentMultisportRemoval(t *testing.T) {
	e := newFUEnv(t)
	parent, leg, a, b := e.source(nil), e.source(nil), e.source(nil), e.source(nil)
	e.exec(`UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent)
	e.exec(`UPDATE activities SET parent_id=$1 WHERE id=$2`, parent, leg)
	e.exec(`UPDATE activities SET sport_type='unknown' WHERE id=$1`, a)
	g, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, []string{a, b, parent}, parent, "")
	if err != nil {
		t.Fatal(err)
	}
	// Run both contenders after deletion has locked the parent, while
	// every member still exists. Neither may wait for the delete to commit.
	contended := false
	db := &database.DB{Pool: hookedTestPool(t, queryHook{text: "UPDATE import_queue SET status = 'resolved'", onStart: func() {
		contended = true
		ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
		defer cancel()
		done := make(chan error, 2)
		for range 2 {
			go func() { done <- e.h.DB.ReconcileRecordingSports(ctx, e.userID, g.ID) }()
		}
		for range 2 {
			if err := <-done; !database.IsRecordingGroupBusy(err) {
				t.Errorf("deleting parent: %v", err)
			}
		}
	}})}
	if err := db.DeleteActivity(e.ctx, e.userID, parent); err != nil || !contended {
		t.Fatalf("delete: %v, overlapped=%v", err, contended)
	}
	runRecordingSports(t, e.h, e.userID)
	if e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND parent_id IS NULL`, leg) != 1 ||
		e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND sport_type='running'`, a) != 1 {
		t.Fatal("did not compare the remaining members")
	}
}
