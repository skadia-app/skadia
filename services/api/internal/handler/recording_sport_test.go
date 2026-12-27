package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func TestSetRecordingGroupSportTypeRecomputesMovingTime(t *testing.T) {
	f := newSportFlowFixture(t)
	id := f.activity(t, buildReprocessSportTestGPX("walking"), sportFlowActivity{
		sportType: "walking", parsedSportType: "walking",
	})
	f.reprocess(t, id, "streams", "metrics")
	other := insertMinimalActivity(t, f.h.DB, f.userID)
	group, err := f.h.DB.CreateRecordingGroup(t.Context(), f.userID, []string{id, other}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		var moving, file int
		if err := f.pool.QueryRow(t.Context(), `
			SELECT a.moving_time_s, d.file_value::int
			FROM activities a JOIN activity_value_decisions d ON d.activity_id = a.id
			WHERE a.id = $1 AND d.metric = 'moving_time'`, id).Scan(&moving, &file); err != nil {
			t.Fatal(err)
		}
		if moving != want || file != want {
			t.Fatalf("moving time = %d s, file value = %d s, want %d s", moving, file, want)
		}
	}
	// The middle ten minutes count when walking but not when running.
	check(1200)
	if rr := doSetGroupSportType(t, f.h, f.userID, group.ID, []byte(`{"sport_type":"running"}`)); rr.Code != http.StatusOK {
		t.Fatalf("sport choice: %d %s", rr.Code, rr.Body.String())
	}
	check(600)
}

func TestSportChangeMovingTimeInputs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		timer *int
		want  int
	}{
		{"same threshold", new(400), 1200},
		{"no original", nil, 600},
		{"timer", new(400), 400},
		{"no points", nil, 1200},
		{"trim", nil, 300},
		{"decision", nil, 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEditWindowFixture(t)
			ctx := t.Context()
			id := f.activity(t, buildReprocessSportTestGPX("walking"), sportFlowActivity{sportType: "walking", parsedSportType: "walking"})
			f.reprocess(t, id, "streams", "metrics")
			if tc.name == "trim" {
				act, err := f.h.DB.GetActivity(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				f.postEdit(t, "trim", id, map[string]string{"trim_start": act.StartedAt.Add(5 * time.Minute).Format(time.RFC3339), "trim_end": act.StartedAt.Add(15 * time.Minute).Format(time.RFC3339)})
			} else {
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id=NULL,timer_time_s=$2 WHERE id=$1`, id, tc.timer); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "no points" {
				if _, err := f.pool.Exec(ctx, `DELETE FROM activity_streams WHERE activity_id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "decision" {
				if _, err := f.h.DB.ApplyActivityTotals(ctx, id, database.TotalsOptions{UserDecision: &database.UserDecision{Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceFile}}); err != nil {
					t.Fatal(err)
				}
			}
			other := insertMinimalActivity(t, f.h.DB, f.userID)
			group, err := f.h.DB.CreateRecordingGroup(ctx, f.userID, []string{id, other}, id, "")
			if err != nil {
				t.Fatal(err)
			}
			body := `{"sport_type":"running"}`
			if tc.name == "same threshold" {
				body = `{"is_indoor":true}`
			}
			if rr := doSetGroupSportType(t, f.h, f.userID, group.ID, []byte(body)); rr.Code != http.StatusOK {
				t.Fatalf("PATCH %d %s", rr.Code, rr.Body)
			}
			var moving, file int
			var userChoice bool
			err = f.pool.QueryRow(ctx, `SELECT a.moving_time_s,d.file_value::int,COALESCE(d.origin='user' AND d.source='file',false)
    FROM activities a JOIN activity_value_decisions d ON d.activity_id=a.id WHERE a.id=$1 AND d.metric='moving_time'`, id).Scan(&moving, &file, &userChoice)
			if err != nil || moving != tc.want || file != tc.want || userChoice != (tc.name == "decision") {
				t.Fatalf("moving=%d file=%d choice=%v want %d: %v", moving, file, userChoice, tc.want, err)
			}
		})
	}
}

// Run a fresh worker, without a snapshot of the old sport or request state.
func runSportChanges(t *testing.T, h *Handler, userID string) {
	t.Helper()
	ctx := t.Context()
	const worker = "sport-refresh"
	if _, err := h.DB.EnsureSportChangeJobs(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := h.DB.ClaimUserLeaseJob(ctx, worker, userID, []string{database.JobTypeSportChanges}, time.Minute)
	if err != nil || job == nil {
		t.Fatalf("claim: %v %v", job, err)
	}
	if err := h.runSportChangeJob(ctx, job, worker, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestSportChangeAfterCommitAndFileFailure(t *testing.T) {
	e := newFUEnv(t)
	a, b := e.source(fuPositions()), e.source(nil)
	e.exec(`UPDATE activities SET sport_type='walking' WHERE id=ANY($1)`, []string{a, b})
	if err := e.h.DB.EnsureActivityTrack(e.ctx, a); err != nil {
		t.Fatal(err)
	}
	group, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, []string{a, b}, a, "")
	if err != nil {
		t.Fatal(err)
	}
	e.srPoison(a)
	if _, err := e.h.DB.SetRecordingGroupSportType(e.ctx, e.userID, group.ID, database.RecordingGroupSportTuple{SportType: "running"}); err != nil {
		t.Fatal(err)
	}
	// An older stream worker may have acknowledged its own requests already.
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id=$1`, e.userID)
	e.h.ActivitySync = e.h.NewActivityReconciler()
	e.h.ActivitySync.RefreshFilePath = func(_ context.Context, _, id string) error {
		if id == a {
			return errors.New("storage unavailable")
		}
		return nil
	}
	runSportChanges(t, e.h, e.userID)
	if e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1 AND attempts=1 AND retry_at>now()`, a) != 1 ||
		e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1`, b) != 0 {
		t.Fatal("failed work lost or other activity blocked")
	}
	if e.srCount(`SELECT count(*) FROM best_efforts WHERE activity_id=$1`, a) == 0 ||
		e.srCount(`SELECT count(*) FROM activities WHERE id=$1 AND computed_tss>0`, a) == 0 ||
		e.srCount(`SELECT count(*) FROM heatmap_lines WHERE activity_id=$1 AND sport_type='running'`, a) == 0 {
		t.Fatalf("incomplete results: %+v", e.state(a))
	}
	e.exec(`UPDATE activity_sport_changes SET retry_at=now() WHERE activity_id=$1`, a)
	e.h.ActivitySync = nil
	runSportChanges(t, e.h, e.userID)
	if e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1`, a) != 0 {
		t.Fatal("retry did not finish")
	}
}

func TestSportChangeNewChoiceDuringFileWrite(t *testing.T) {
	f := newSportFlowFixture(t)
	ctx := t.Context()
	id := f.activity(t, buildReprocessSportTestGPX("walking"), sportFlowActivity{sportType: "walking", parsedSportType: "walking"})
	f.reprocess(t, id, "streams", "metrics")
	info, err := f.h.DB.GetActivityReprocessInfo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	file := info.FileID
	other := insertMinimalActivity(t, f.h.DB, f.userID)
	group, err := f.h.DB.CreateRecordingGroup(ctx, f.userID, []string{id, other}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	choose := func(sport string) error {
		_, err := f.h.DB.SetRecordingGroupSportType(ctx, f.userID, group.ID, database.RecordingGroupSportTuple{SportType: sport})
		return err
	}
	if err := choose("running"); err != nil {
		t.Fatal(err)
	}
	f.h.ActivitySync = &activitysync.Reconciler{DB: f.h.DB, RefreshFilePath: func(_ context.Context, _, activityID string) error {
		if activityID == id {
			return choose("walking")
		}
		return nil
	}}
	if err := f.h.refreshChosenSports(ctx, f.userID, []string{id}, false); err != nil {
		t.Fatal(err)
	}
	f.h.ActivitySync = nil
	runSportChanges(t, f.h, f.userID)
	var moving int
	if err := f.pool.QueryRow(ctx, `SELECT moving_time_s FROM activities WHERE id=$1`, id).Scan(&moving); err != nil || moving != 1200 {
		t.Fatalf("latest moving time %d: %v", moving, err)
	}
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()
	meta, err := sidecar.ReadMeta(f.fs.metas[file+".meta"])
	if err != nil || meta.SportType != "walking" {
		t.Fatalf("stale companion: %v %v", meta, err)
	}
}

func TestFusionSportChoiceMovingTime(t *testing.T) {
	for _, name := range []string{"group", "standalone", "same threshold", "different sports"} {
		t.Run(name, func(t *testing.T) {
			e := newFUEnv(t)
			req := e.request()
			req.Sport = &FusionSportSelection{SportType: "running"}
			e.exec(`UPDATE activities SET sport_type='walking',moving_time_s=35,timer_time_s=50 WHERE id=ANY($1)`, req.Sources)
			if name == "different sports" {
				// The second source supplies the time. The first is already
				// running and would incorrectly keep the old time.
				e.exec(`UPDATE activities SET sport_type='running' WHERE id=$1`, req.Sources[0])
				e.exec(`UPDATE activities SET description='Timing source', avg_heart_rate=145, max_heart_rate=170 WHERE id=$1`, req.Sources[1])
			}
			if name == "same threshold" {
				req.Sport = &FusionSportSelection{SportType: "walking", IsIndoor: new(true)}
			}
			if name == "group" {
				g, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, req.Sources, req.Sources[0], "")
				if err != nil {
					t.Fatal(err)
				}
				req.GroupID = &g.ID
			}
			id := e.merge(req)
			var moving int
			if err := e.pool.QueryRow(e.ctx, `SELECT moving_time_s FROM activities WHERE id=$1`, id).Scan(&moving); err != nil {
				t.Fatal(err)
			}
			points, err := e.h.DB.GetStreamPoints(e.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			want := activityutil.WindowMovingTime(points, "running", "", fuSeconds-1, nil)
			if want <= 50 {
				t.Fatal("merged stream does not distinguish the source timer")
			}
			if name == "same threshold" {
				want = 35
			}
			if moving != want {
				t.Fatalf("moving time=%d, want %d, source=35, timer=50", moving, want)
			}
			if e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1 AND NOT moving_time`, id) != 1 {
				t.Fatal("missing durable refresh of merged activity")
			}
			if name != "group" {
				return
			}
			if e.srCount(`SELECT count(*) FROM activity_sport_changes WHERE activity_id=ANY($1) AND moving_time`, req.Sources) != 2 {
				t.Fatal("missing group members")
			}
			e.due()
			runSportChanges(t, e.h, e.userID)
			raw, err := e.h.ShadowFS.GetCompanionAt(e.ctx, sidecar.MetaPath(e.userID, id, nil))
			if err != nil {
				t.Fatal(err)
			}
			meta, err := sidecar.ReadMeta(raw)
			if err != nil || !meta.Fusion || len(meta.FusionMembers) == 0 || meta.SportType != "running" {
				t.Fatalf("fusion companion: %+v %v", meta, err)
			}
		})
	}
}

func TestSportChangeRetryAfterFileMove(t *testing.T) {
	f := newSportFlowFixture(t)
	ctx := t.Context()
	data := buildReprocessSportTestGPX("walking")
	id := f.activity(t, data, sportFlowActivity{sportType: "walking", parsedSportType: "walking"})
	f.reprocess(t, id, "streams", "metrics")
	base := t.TempDir()
	old := filepath.Join(f.userID, "walking.gpx")
	if err := os.MkdirAll(filepath.Join(base, f.userID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, old), data, 0o600); err != nil {
		t.Fatal(err)
	}
	var file string
	if err := f.pool.QueryRow(ctx, `UPDATE user_files SET storage_path=$1,parent_id=$2,parent_type='activity'
 WHERE id=(SELECT file_id FROM activities WHERE id=$2) RETURNING id`, old, id).Scan(&file); err != nil {
		t.Fatal(err)
	}
	f.h.ShadowFS = shadowfs.NewUnifiedShadowFS(f.pool, shadowfs.NewLocalBackend(base), nil, "local", base, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	other := insertMinimalActivity(t, f.h.DB, f.userID)
	group, err := f.h.DB.CreateRecordingGroup(ctx, f.userID, []string{id, other}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.DB.SetRecordingGroupSportType(ctx, f.userID, group.ID, database.RecordingGroupSportTuple{SportType: "running"}); err != nil {
		t.Fatal(err)
	}
	f.h.ActivitySync = f.h.NewActivityReconciler()
	f.h.ActivitySync.RefreshFilePath = func(ctx context.Context, userID, activityID string) error {
		moved, err := shadowfs.RefreshActivityFilePath(ctx, shadowfs.ActivityFileRefreshRequest{
			Pool: f.pool, BasePath: base, UserID: userID, ActivityID: activityID, SchemaOverride: "{year}/{sport}",
		})
		if moved {
			return errors.New("interrupted after registration")
		}
		return err
	}
	runSportChanges(t, f.h, f.userID)
	var path string
	if err := f.pool.QueryRow(ctx, `SELECT storage_path FROM user_files WHERE id=$1 AND NOT is_renaming`, file).Scan(&path); err != nil || path == old {
		t.Fatalf("move: %q %v", path, err)
	}
	if tag, err := f.pool.Exec(ctx, `UPDATE activity_sport_changes SET retry_at=now() WHERE activity_id=$1`, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lost request: %v", err)
	}
	runSportChanges(t, f.h, f.userID)
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM user_files f JOIN activities a ON a.file_id=f.id
 WHERE f.user_id=$1 AND f.file_type='activity' AND f.storage_path=$2 AND f.id=$3 AND f.has_sidecar
 AND NOT EXISTS(SELECT FROM activity_sport_changes q WHERE q.activity_id=a.id)`, f.userID, path, file).Scan(&n); err != nil || n != 1 {
		t.Fatalf("registrations %d: %v", n, err)
	}
	got, err := os.ReadFile(filepath.Join(base, path))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("original changed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(base, path) + ".meta")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := sidecar.ReadMeta(raw)
	if err != nil || meta.SportType != "running" {
		t.Fatalf("new companion: %+v %v", meta, err)
	}
}

func (f sportFlowFixture) chooseGroupSport(t *testing.T, id, sport string) {
	t.Helper()
	other := insertMinimalActivity(t, f.h.DB, f.userID)
	group, err := f.h.DB.CreateRecordingGroup(t.Context(), f.userID, []string{id, other}, id, "")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"sport_type":"` + sport + `"}`)
	if rr := doSetGroupSportType(t, f.h, f.userID, group.ID, body); rr.Code != http.StatusOK {
		t.Fatalf("choice: %d %s", rr.Code, rr.Body)
	}
}

func TestSportChangeDeviceOriginals(t *testing.T) {
	for _, tc := range []struct {
		format string
		data   []byte
		timer  int
	}{
		{"fit", buildReprocessSportTestFIT(t), 1200},
		{"tcx", bytes.Replace(buildReprocessSportTestTCX(), []byte(">1200<"), []byte(">900<"), 1), 900},
	} {
		t.Run(tc.format, func(t *testing.T) {
			f := newEditWindowFixture(t)
			id := f.importedFile(t, tc.format, tc.data)
			if got := f.windowState(t, id).moving; got != 600 {
				t.Fatalf("initial moving time = %d", got)
			}
			f.chooseGroupSport(t, id, "walking")
			f.checkTimer(t, id, tc.timer)
			if got := f.windowState(t, id).moving; got != tc.timer {
				t.Fatalf("moving time = %d, want device limit %d", got, tc.timer)
			}
		})
	}
}

type unavailableSportStorage struct{ sportFlowShadowFS }

func (unavailableSportStorage) Get(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errors.New("temporary read error")
}

func TestSportChangeUnusableOriginal(t *testing.T) {
	for _, name := range []string{"missing", "parse", "hash", "temporary"} {
		t.Run(name, func(t *testing.T) {
			f := newEditWindowFixture(t)
			ctx := t.Context()
			raw := buildReprocessSportTestGPX("walking")
			id := f.activity(t, raw, sportFlowActivity{sportType: "walking", parsedSportType: "walking"})
			f.reprocess(t, id, "streams", "metrics")
			var file string
			// A stored timer distinguishes fallback from a successful GPX read.
			if err := f.pool.QueryRow(ctx, `UPDATE activities SET timer_time_s=400 WHERE id=$1 RETURNING file_id::text`, id).Scan(&file); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "missing":
				f.fs.mu.Lock()
				delete(f.fs.blobs, file)
				f.fs.mu.Unlock()
			case "parse":
				f.fs.mu.Lock()
				f.fs.blobs[file] = []byte("<gpx><trk>")
				f.fs.mu.Unlock()
			case "hash":
				if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_hash=repeat('a',64) WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			case "temporary":
				f.h.ShadowFS = unavailableSportStorage{f.fs}
			}
			f.chooseGroupSport(t, id, "running")
			want := 400
			if name == "temporary" {
				want = 1200
			}
			if got := f.windowState(t, id).moving; got != want {
				t.Fatalf("moving time %d, want %d", got, want)
			}
			var pending int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1`, id).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if name == "parse" || name == "hash" {
				f.fs.mu.Lock()
				defer f.fs.mu.Unlock()
				meta, err := sidecar.ReadMeta(f.fs.metas[file+".meta"])
				if pending != 0 || err != nil || meta.SportType != "running" {
					t.Fatalf("pending=%d meta=%v err=%v", pending, meta, err)
				}
				return
			}
			f.h.ShadowFS = f.fs
			f.fs.mu.Lock()
			f.fs.blobs[file] = raw
			f.fs.mu.Unlock()
			if tag, err := f.pool.Exec(ctx, `UPDATE activity_sport_changes SET retry_at=now() WHERE activity_id=$1 AND moving_time AND attempts=1 AND crashes=0`, id); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("missing retry: %v", err)
			}
			runSportChanges(t, f.h, f.userID)
			if got := f.windowState(t, id).moving; got != 600 {
				t.Fatalf("did not use restored original: %d", got)
			}
		})
	}
}

func TestSportChangeCommittedChoiceSurvivesContentionAndPanic(t *testing.T) {
	for _, name := range []string{"locked", "panic"} {
		t.Run(name, func(t *testing.T) {
			f := newSportFlowFixture(t)
			ctx := t.Context()
			id := insertMinimalActivity(t, f.h.DB, f.userID)
			wantFailures := 0
			if name == "locked" {
				unlock, err := f.h.DB.AcquireActivityPostProcessLock(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			} else {
				wantFailures = 1
				f.h.ActivitySync = &activitysync.Reconciler{DB: f.h.DB, RefreshFilePath: func(_ context.Context, _, a string) error {
					if a == id {
						panic("storage panic")
					}
					return nil
				}}
			}
			f.chooseGroupSport(t, id, "running")
			var n int
			err := f.pool.QueryRow(ctx, `SELECT count(*) FROM activities a JOIN activity_sport_changes c ON a.id=c.activity_id
				WHERE a.user_id=$1 AND a.id=$2 AND a.sport_type='running' AND c.attempts=$3
				AND c.crashes=0 AND c.claim_id IS NULL AND c.retry_at>now()`, f.userID, id, wantFailures).Scan(&n)
			if err != nil || n != 1 {
				t.Fatalf("choice and pending work: %d %v", n, err)
			}
		})
	}
}

func TestFusionSportChoiceFailures(t *testing.T) {
	for _, tc := range []struct {
		name, statement, detail string
		stitch                  bool
	}{
		{"optional", "coalesce(t.training_load_peak", "", false},
		{"timeline", "SELECT $1, t.time FROM (", "failed to build unified timeline", false},
		{"stitched GPS", "SELECT time, lat, lng, altitude_m, speed_ms, distance_m, heading, gps_accuracy_m", "GPS merge failed", true},
		{"finalize", "INSERT INTO activity_streams SELECT * FROM merged_streams_tmp_", "failed to finalize streams", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkFusionSportFailure(t, tc.statement, tc.detail, tc.stitch)
		})
	}
}

func checkFusionSportFailure(t *testing.T, statement, detail string, stitch bool) {
	t.Helper()
	for _, busy := range []bool{true, false} {
		ctx := t.Context()
		f := newOptionalStepsFixture(t)
		held, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer held.Rollback(ctx) //nolint:errcheck
		const lock = `SELECT pg_advisory_xact_lock(hashtext($1))`
		if _, err := held.Exec(ctx, lock, f.user); err != nil {
			t.Fatal(err)
		}
		matches := sqlContains(statement)
		tx := &mockTx{}
		tx.shouldFail = func(sql string) bool {
			if !matches(sql) {
				return false
			}
			if busy {
				// Time out in the actual merge transaction, including inside savepoints.
				_, tx.injectedErr = tx.Tx.Exec(ctx, lock, f.user)
			}
			return true
		}
		rr := f.merge(ctx, tx, func(req *FusionMergeRequest) {
			req.Sport = &FusionSportSelection{SportType: "running"}
			if stitch {
				req.FieldMap["gps"] = "fuse"
			}
		})
		if !tx.tripped.Load() {
			t.Fatal("statement did not run")
		}
		if !busy && detail == "" {
			if rr.Code != http.StatusCreated || !bytes.Contains(rr.Body.Bytes(), []byte("session fields")) {
				t.Fatalf("missing warning: %d %s", rr.Code, rr.Body)
			}
			continue
		}
		if busy {
			if rr.Code != http.StatusConflict || !bytes.Contains(rr.Body.Bytes(), []byte(`"code":"fusion_busy"`)) {
				t.Fatalf("expected busy: %d %s", rr.Code, rr.Body)
			}
		} else if rr.Code != http.StatusInternalServerError ||
			!bytes.Contains(rr.Body.Bytes(), []byte(`"detail":"`+detail+`"`)) || bytes.Contains(rr.Body.Bytes(), []byte("SQLSTATE")) {
			t.Fatalf("expected only the public stream error: %d %s", rr.Code, rr.Body)
		}
		tx.requireClosed(t)
		var total, hidden, queued int
		err = f.pool.QueryRow(ctx, `SELECT count(*),count(a.parent_id),count(c.activity_id)
			FROM activities a LEFT JOIN activity_sport_changes c ON c.activity_id=a.id WHERE a.user_id=$1`, f.user).Scan(&total, &hidden, &queued)
		if err != nil || total != 2 || hidden != 0 || queued != 0 {
			t.Fatalf("stored %d, hidden %d, queued %d: %v", total, hidden, queued, err)
		}
	}
}

func TestSportChangeWaitsForTotalsBeforeReadingOriginal(t *testing.T) {
	f := newEditWindowFixture(t)
	ctx := t.Context()
	db := f.h.DB
	id := f.activity(t, buildReprocessSportTestGPX("walking"), sportFlowActivity{sportType: "walking", parsedSportType: "walking"})
	f.reprocess(t, id, "streams", "metrics")
	reads := 0
	f.h.ShadowFS = chosenWhileParsing{f.fs, func() { reads++ }}
	if err := db.SetRuleSourcesUnavailable(ctx, f.userID, id, true, "totals"); err != nil {
		t.Fatal(err)
	}
	f.chooseGroupSport(t, id, "running")
	if n, err := db.CountSportChanges(ctx, f.userID); err != nil || n != 0 {
		t.Fatalf("due while totals unavailable: %d %v", n, err)
	}
	if item, err := db.ClaimSportChange(ctx, f.userID, id); err != nil || item != nil {
		t.Fatalf("claimed while totals unavailable: %v %v", item, err)
	}
	if _, err := db.EnsureSportChangeJobs(ctx); err != nil {
		t.Fatal(err)
	}
	var jobs int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE user_id=$1 AND job_type=$2`,
		f.userID, database.JobTypeSportChanges).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("started while totals unavailable: %d %v", jobs, err)
	}
	// The inputs can also become unavailable after a successful claim.
	item := &database.SportChange{ActivityID: id, MovingTime: true}
	if err := f.h.refreshSportChange(ctx, f.userID, item, false); !database.IsRecordingGroupBusy(err) || reads != 0 {
		t.Fatalf("blocked refresh read the recording %d times: %v", reads, err)
	}
	if err := db.SetRuleSourcesUnavailable(ctx, f.userID, id, false, "totals"); err != nil {
		t.Fatal(err)
	}
	runSportChanges(t, f.h, f.userID)
	if got := f.windowState(t, id).moving; reads == 0 || got != 600 {
		t.Fatalf("original reads = %d, moving time = %d", reads, got)
	}
}
