package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	testCourseNear = "LINESTRING(20 10, 20.001 10.001)"
	testCourseFar  = "LINESTRING(21 11, 21.001 11.001)"
)

// segmentEffortWriters are the ways that store ordinary segment efforts. Each
// covers at least the given segment.
var segmentEffortWriters = map[string]func(t *testing.T, h *Handler, e *importedLiftEnv, segmentID string) error{
	"import": func(t *testing.T, h *Handler, e *importedLiftEnv, _ string) error {
		return MatchActivitySegments(t.Context(), h.DB, e.activityID, e.userID)
	},
	"new segment": func(t *testing.T, h *Handler, e *importedLiftEnv, segmentID string) error {
		return h.recomputeSegmentEffortsForActivity(t.Context(), segmentID, e.activityID, e.userID)
	},
	"run": func(t *testing.T, h *Handler, e *importedLiftEnv, segmentID string) error {
		runID := e.queueRun(t, segmentID)
		h.processSegmentRecalculationRuns(t.Context())
		var status string
		if err := e.h.DB.Pool.QueryRow(t.Context(), `
			SELECT status FROM segment_recalculation_run_activities WHERE run_id = $1`, runID).Scan(&status); err != nil {
			return err
		}
		if status == "failed" {
			return errors.New("the run failed")
		}
		return nil
	},
}

// beforeStoring returns a handler that calls change each time a writer has
// matched and is about to lock the activity, and the number of these calls.
func beforeStoring(t *testing.T, change func(attempt int)) (*Handler, *int) {
	t.Helper()
	attempts := new(int)
	return newTestHandler(t, hookedTestPool(t, queryHook{
		text: "FROM activities WHERE id = $1 FOR NO KEY UPDATE",
		onStart: func() {
			*attempts++
			if change != nil {
				change(*attempts)
			}
		},
	})), attempts
}

type storedEffort struct {
	elapsedS  int
	sportType string
}

func (e *importedLiftEnv) efforts(t *testing.T, segmentID string) []storedEffort {
	t.Helper()
	rows, err := e.h.DB.Pool.Query(t.Context(), `
		SELECT elapsed_time_s, sport_type FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL ORDER BY started_at`, segmentID, e.activityID)
	if err != nil {
		t.Fatalf("load efforts: %v", err)
	}
	efforts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (s storedEffort, err error) {
		return s, row.Scan(&s.elapsedS, &s.sportType)
	})
	if err != nil {
		t.Fatalf("load efforts: %v", err)
	}
	return efforts
}

func (e *importedLiftEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.h.DB.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (e *importedLiftEnv) moveCourse(t *testing.T, segmentID, track string) {
	t.Helper()
	e.exec(t, `UPDATE segment_versions SET track = ST_GeomFromText($2, 4326) WHERE segment_id = $1`, segmentID, track)
}

// useGPSDistance lets the distance and speed of the activity come from its
// positions.
func (e *importedLiftEnv) useGPSDistance(t *testing.T) {
	t.Helper()
	e.exec(t, `INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, applied_value)
		VALUES ($1, $2, 'distance', 'gps', 'user', 150)`, e.activityID, e.userID)
	e.exec(t, `UPDATE activities SET distance_source = 'computed' WHERE id = $1`, e.activityID)
}

// Efforts always belong to the stored state of the activity and the segment,
// also if one of them changes between matching and storing.
func TestSegmentEffortsMatchTheStoredState(t *testing.T) {
	matched := []storedEffort{{15, "cycling"}}
	for name, tc := range map[string]struct {
		startsFar bool
		newRun    bool
		change    func(t *testing.T, e *importedLiftEnv, segmentID string)
		want      []storedEffort
	}{
		"segment moves away": {change: func(t *testing.T, e *importedLiftEnv, segmentID string) {
			e.moveCourse(t, segmentID, testCourseFar)
		}},
		"segment moves away and is recalculated": {newRun: true, change: func(t *testing.T, e *importedLiftEnv, segmentID string) {
			e.moveCourse(t, segmentID, testCourseFar)
			if _, _, err := e.h.DB.SeedSegmentRecalculationRun(t.Context(), e.userID, database.SegmentRecalculationScope{
				SegmentID: segmentID, Audience: database.SegmentUser(e.userID), OperationID: uuid.NewString(),
			}, "test", nil); err != nil {
				t.Fatalf("seed run: %v", err)
			}
		}},
		"segment moves here": {startsFar: true, change: func(t *testing.T, e *importedLiftEnv, segmentID string) {
			e.moveCourse(t, segmentID, testCourseNear)
		}, want: matched},
		"sport": {change: func(t *testing.T, e *importedLiftEnv, _ string) {
			e.exec(t, `UPDATE activities SET sport_type = 'running' WHERE id = $1`, e.activityID)
		}, want: []storedEffort{{15, "running"}}},
		"points": {change: func(t *testing.T, e *importedLiftEnv, _ string) {
			e.exec(t, `DELETE FROM activity_streams WHERE activity_id = $1`, e.activityID)
			insertStreams(t, e.h.DB, e.activityID, e.points(6*time.Second))
		}, want: []storedEffort{{30, "cycling"}}},
		"trim": {change: func(t *testing.T, e *importedLiftEnv, _ string) {
			e.exec(t, `UPDATE activities SET ended_at = started_at + INTERVAL '6 seconds' WHERE id = $1`, e.activityID)
		}},
		"distance source": {change: func(t *testing.T, e *importedLiftEnv, _ string) {
			e.useGPSDistance(t)
		}, want: matched},
	} {
		for writer, write := range segmentEffortWriters {
			t.Run(name+"/"+writer, func(t *testing.T) {
				e := newImportedLiftEnv(t)
				segmentID := e.drawn
				if tc.startsFar {
					segmentID = insertTestSegment(t, e.h.DB.Pool, e.userID, TestSegmentOpts{Track: testCourseFar})
					t.Cleanup(func() { _, _ = e.h.DB.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segmentID) })
				}
				h, attempts := beforeStoring(t, func(attempt int) {
					if attempt == 1 {
						tc.change(t, e, segmentID)
					}
				})
				if err := write(t, h, e, segmentID); err != nil {
					t.Fatal(err)
				}
				wantAttempts := 2
				if tc.newRun && writer == "run" {
					wantAttempts++ // the worker goes on to the new run
				}
				if *attempts != wantAttempts {
					t.Errorf("matched %d times, want %d", *attempts, wantAttempts)
				}
				e.h.processSegmentRecalculationRuns(t.Context())
				if got := e.efforts(t, segmentID); fmt.Sprint(got) != fmt.Sprint(tc.want) {
					t.Errorf("efforts %v, want %v", got, tc.want)
				}
				var failed int
				if err := e.h.DB.Pool.QueryRow(t.Context(), `
					SELECT count(*) FROM segment_recalculation_runs
					WHERE segment_id = $1 AND (status = 'failed' OR failed_activities > 0)`, segmentID).Scan(&failed); err != nil || failed != 0 {
					t.Errorf("%d failed runs (%v), want none", failed, err)
				}
			})
		}
	}
}

// Without a change one match is enough, whatever the activity carries.
func TestSegmentMatchIsStoredAtOnce(t *testing.T) {
	for writer, write := range segmentEffortWriters {
		t.Run(writer, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			second := insertTestSegment(t, e.h.DB.Pool, e.userID, TestSegmentOpts{Track: testCourseNear})
			t.Cleanup(func() { _, _ = e.h.DB.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, second) })
			var gearID string
			if err := e.h.DB.Pool.QueryRow(t.Context(), `
				INSERT INTO gear (user_id, name, type, scope) VALUES ($1, 'Test bike', 'bike', 'bike') RETURNING id`, e.userID).Scan(&gearID); err != nil {
				t.Fatalf("insert gear: %v", err)
			}
			e.exec(t, `INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
				VALUES ($1, $2, $3, 'primary', 'manual')`, e.userID, e.activityID, gearID)
			e.exec(t, `UPDATE activities SET ended_at = started_at + INTERVAL '15 seconds' WHERE id = $1`, e.activityID)
			e.useGPSDistance(t)
			h, attempts := beforeStoring(t, nil)
			if err := write(t, h, e, e.drawn); err != nil {
				t.Fatal(err)
			}
			if got := e.efforts(t, e.drawn); *attempts != 1 || len(got) != 1 || got[0].elapsedS != 15 {
				t.Errorf("efforts %v after %d matches, want one of 15 s after 1", got, *attempts)
			}
		})
	}
}

// A recalculation for a period covers whole activities. Which version of the
// segment counts depends on their start, so an effort that lies after the end of
// the period goes with the others.
func TestSegmentRunReplacesAllEffortsOfAnActivity(t *testing.T) {
	for name, tc := range map[string]struct {
		track string
		want  []storedEffort
	}{
		"still on the course": {track: testCourseNear, want: []storedEffort{{15, "cycling"}}},
		"no longer near":      {track: testCourseFar},
	} {
		t.Run(name, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			versionID := segmentCurrentVersionID(t, e.h.DB.Pool, e.drawn)
			e.moveCourse(t, e.drawn, tc.track)
			e.exec(t, `UPDATE segment_versions SET valid_until_at = $2 WHERE id = $1`, versionID, e.startedAt.Add(2*time.Second))
			e.exec(t, `UPDATE segment_efforts SET started_at = $2 WHERE id = $1`, e.drawnEffort, e.startedAt.Add(5*time.Second))
			until := e.startedAt.Add(4 * time.Second)
			e.setVersionBoundsAndQueueRun(t, versionID, nil, &until)
			e.h.processSegmentRecalculationRuns(t.Context())
			if got := e.efforts(t, e.drawn); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("efforts %v, want %v", got, tc.want)
			}
		})
	}
}

// A recalculation keeps the efforts of someone who cannot see the segment at
// the moment. Only the access at the time of storing counts.
func TestSegmentRunKeepsEffortsWithoutAccess(t *testing.T) {
	for name, tc := range map[string]struct {
		grantedAgain bool
		status       string
		reason       string
	}{
		"revoked":                               {status: "skipped", reason: "segment_not_visible"},
		"revoked and granted again on matching": {grantedAgain: true, status: "completed"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			owner, scope := insertTestUser(t, e.h.DB.Pool), uuid.NewString()
			e.exec(t, `INSERT INTO object_access_scopes (id, owner_kind, owner_user_id, scope_kind) VALUES ($1, 'user', $2, 'manual')`, scope, owner)
			e.exec(t, `UPDATE segments SET created_by = $2, visibility = 'shared', access_scope_id = $3 WHERE id = $1`, e.drawn, owner, scope)
			t.Cleanup(func() {
				_, _ = e.h.DB.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, e.drawn)
				_, _ = e.h.DB.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope)
			})
			grant := func() {
				e.exec(t, `INSERT INTO object_access_grants (access_scope_id, principal_kind, principal_user_id, permission)
					VALUES ($1, 'user', $2, 'view')`, scope, e.userID)
			}
			grant()
			runID := e.queueRun(t, e.drawn)
			e.exec(t, `DELETE FROM object_access_grants WHERE access_scope_id = $1`, scope)
			h, attempts := beforeStoring(t, func(int) {
				if tc.grantedAgain {
					grant()
				}
			})
			h.processSegmentRecalculationRuns(t.Context())

			var status, reason, runStatus string
			var processed int
			if err := e.h.DB.Pool.QueryRow(t.Context(), `
				SELECT ra.status, COALESCE(ra.error_code, ''), r.status, r.processed_activities
				FROM segment_recalculation_run_activities ra JOIN segment_recalculation_runs r ON r.id = ra.run_id
				WHERE ra.run_id = $1`, runID).Scan(&status, &reason, &runStatus, &processed); err != nil {
				t.Fatal(err)
			}
			if status != tc.status || reason != tc.reason || runStatus != "completed" || processed != 1 || *attempts != 1 {
				t.Errorf("activity %s (%s), run %s with %d activities after %d matches, want %s (%s), completed with 1 after 1",
					status, reason, runStatus, processed, *attempts, tc.status, tc.reason)
			}
			if id, _ := e.current(t, e.drawn); (id == e.drawnEffort) == tc.grantedAgain {
				t.Errorf("effort %s, before the run %s", id, e.drawnEffort)
			}
		})
	}
}

// A writer gives up when the data does not come to rest, and keeps the efforts.
func TestSegmentMatchGivesUpAfterRepeatedChanges(t *testing.T) {
	for writer, write := range segmentEffortWriters {
		t.Run(writer, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			h, attempts := beforeStoring(t, func(int) {
				e.exec(t, `UPDATE activities SET started_at = started_at - INTERVAL '1 second' WHERE id = $1`, e.activityID)
			})
			if err := write(t, h, e, e.drawn); err == nil {
				t.Error("no error")
			}
			want := 3
			if writer == "run" {
				want++ // ending the failed activity takes the same lock
			}
			if id, _ := e.current(t, e.drawn); id != e.drawnEffort || *attempts != want {
				t.Errorf("effort %s after %d locks of the activity, want the old one after %d", id, *attempts, want)
			}
		})
	}
}

// A transaction that the database ended because of a deadlock is repeated.
func TestSegmentEffortsRepeatAfterDeadlock(t *testing.T) {
	for name, tc := range map[string]struct {
		write func(ctx context.Context, db *database.DB, activityID, userID string) error
		want  []storedEffort
	}{
		"match": {write: MatchActivitySegments, want: []storedEffort{{15, "cycling"}}},
		"recording without positions": {write: func(ctx context.Context, db *database.DB, activityID, userID string) error {
			return db.RetireActivitySegments(ctx, userID, activityID)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			name := "test_deadlock_" + randomHex(6)
			e.exec(t, `CREATE SEQUENCE `+name)
			e.exec(t, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN
					IF NEW.activity_id = '`+e.activityID+`' AND nextval('`+name+`') = 1 THEN
						RAISE EXCEPTION 'deadlock' USING ERRCODE = '40P01';
					END IF;
					RETURN NEW;
				END $$`)
			t.Cleanup(func() {
				_, _ = e.h.DB.Pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+name+` ON segment_efforts`)
				_, _ = e.h.DB.Pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS `+name)
				_, _ = e.h.DB.Pool.Exec(context.Background(), `DROP SEQUENCE IF EXISTS `+name)
			})
			e.exec(t, `CREATE TRIGGER `+name+` BEFORE INSERT OR UPDATE ON segment_efforts FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
			if err := tc.write(t.Context(), e.h.DB, e.activityID, e.userID); err != nil {
				t.Fatal(err)
			}
			var writes int
			if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT last_value FROM `+name).Scan(&writes); err != nil {
				t.Fatal(err)
			}
			if got := e.efforts(t, e.drawn); writes < 2 || fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("efforts %v after %d writes, want %v after a repetition", got, writes, tc.want)
			}
		})
	}
}

// An activity deleted meanwhile has nothing left to store.
func TestSegmentMatchOfDeletedActivity(t *testing.T) {
	e := newImportedLiftEnv(t)
	h, attempts := beforeStoring(t, func(int) {
		e.exec(t, `DELETE FROM activities WHERE id = $1`, e.activityID)
	})
	scope := database.SegmentMatchScope{ActivityID: e.activityID, UserID: e.userID}
	if ids, err := replaceSegmentEfforts(t.Context(), h.DB, scope, nil); err != nil || len(ids) != 0 || *attempts != 1 {
		t.Errorf("segments %v, error %v after %d matches, want none after 1", ids, err, *attempts)
	}
	if ids, err := replaceSegmentEfforts(t.Context(), h.DB, scope, nil); err != nil || len(ids) != 0 {
		t.Errorf("segments %v, error %v, want none", ids, err)
	}
}

// points are the positions of the activity along its course.
func (e *importedLiftEnv) points(every time.Duration) []model.StreamPoint {
	var points []model.StreamPoint
	for i := range 6 {
		points = append(points, model.StreamPoint{
			Time: e.startedAt.Add(time.Duration(i) * every),
			Lat:  new(10 + float64(i)*0.0002),
			Lng:  new(20 + float64(i)*0.0002),
		})
	}
	return points
}

// A run whose activities are locked by another process for a moment is not left
// behind: that process may be stopped before it gets to them.
func TestWorkerWaitsForLockedRun(t *testing.T) {
	e := newImportedLiftEnv(t)
	runID := e.queueRun(t, e.drawn)
	tx, err := e.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM segment_recalculation_runs WHERE id = $1 FOR UPDATE`, runID); err != nil {
		t.Fatal(err)
	}
	unlocked := make(chan error, 1)
	time.AfterFunc(500*time.Millisecond, func() { unlocked <- tx.Rollback(context.Background()) })
	e.h.processSegmentRecalculationRuns(t.Context())
	if err := <-unlocked; err != nil {
		t.Fatal(err)
	}
	var status string
	if err := e.h.DB.Pool.QueryRow(t.Context(), `SELECT status FROM segment_recalculation_runs WHERE id = $1`, runID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "completed" {
		t.Errorf("run is %s after its lock was released, want completed", status)
	}
}

// The efforts of a new segment are ranked, counted and observed.
func TestSegmentBackfillRefreshesTheSegment(t *testing.T) {
	e := newImportedLiftEnv(t)
	e.exec(t, `UPDATE segments SET effort_count = $2 WHERE id = $1`, e.drawn, 99)
	e.h.backfillSegmentEfforts(t.Context(), e.userID, e.drawn, nil)
	var efforts, observations int
	var counted bool
	if err := e.h.DB.Pool.QueryRow(t.Context(), `
		SELECT count(DISTINCT se.id), count(o.id), (SELECT effort_count <> $2 FROM segments WHERE id = $1)
		FROM segment_efforts se
		LEFT JOIN target_activity_observations o ON o.source_effort_id = se.id AND o.superseded_at IS NULL
		WHERE se.segment_id = $1 AND se.superseded_at IS NULL`, e.drawn, 99).Scan(&efforts, &observations, &counted); err != nil {
		t.Fatal(err)
	}
	if efforts == 0 || observations != efforts || !counted {
		t.Errorf("%d observations of %d efforts, counted: %t", observations, efforts, counted)
	}
}

func TestSegmentEligibilityChangesBeforeStore(t *testing.T) {
	for _, mode := range []string{"visibility", "repeated visibility", "deny", "allow"} {
		t.Run(mode, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			changeRule := func(allow bool) {
				e.exec(t, `UPDATE segment_versions SET eligibility_allowed_predicates_set=NOT $2::bool,eligibility_allowed_predicates='[]' WHERE segment_id=$1`, e.drawn, allow)
			}
			if mode == "allow" {
				changeRule(false)
			}
			h, attempts := beforeStoring(t, func(attempt int) {
				if attempt != 1 && mode != "repeated visibility" {
					return
				}
				switch mode {
				case "deny", "allow":
					changeRule(mode == "allow")
				default:
					e.exec(t, `WITH changed AS (UPDATE segments SET visibility=CASE visibility WHEN 'private' THEN 'public' ELSE 'private' END WHERE id=$1 RETURNING visibility)
 UPDATE segment_versions SET eligibility_visibility=changed.visibility FROM changed WHERE segment_id=$1`, e.drawn)
				}
			})
			err := MatchActivitySegments(t.Context(), h.DB, e.activityID, e.userID)
			if mode == "repeated visibility" {
				id, _ := e.current(t, e.drawn)
				if err == nil || *attempts != 3 || id != e.drawnEffort {
					t.Fatalf("after %d attempts: %s %v", *attempts, id, err)
				}
				return
			}
			if err != nil || *attempts != 2 {
				t.Fatalf("after %d attempts: %v", *attempts, err)
			}
			got := e.efforts(t, e.drawn)
			if mode == "deny" {
				if len(got) != 0 {
					t.Fatalf("denied: %v", got)
				}
			} else if len(got) != 1 || got[0].elapsedS != 15 {
				t.Fatalf("matched: %v", got)
			}
		})
	}
}

func TestSegmentEligibilityRecalculationRemovesEfforts(t *testing.T) {
	for _, rule := range []string{`[{"sport":"running"}]`, `[]`} {
		t.Run(rule, func(t *testing.T) {
			e := newImportedLiftEnv(t)
			e.exec(t, `UPDATE segment_versions SET eligibility_allowed_predicates_set=true,eligibility_allowed_predicates=$2::jsonb WHERE segment_id=$1`, e.drawn, rule)
			_, total, err := e.h.DB.SeedSegmentRecalculationRun(t.Context(), e.userID, database.SegmentRecalculationScope{SegmentID: e.drawn, Audience: database.SegmentUser(e.userID), OperationID: uuid.NewString()}, "test", nil)
			if err != nil || total != 1 {
				t.Fatalf("queued %d: %v", total, err)
			}
			e.h.processSegmentRecalculationRuns(t.Context())
			if got := e.efforts(t, e.drawn); len(got) != 0 {
				t.Fatalf("remaining efforts: %v", got)
			}
		})
	}
}

func TestSegmentEligibilityUnreadableRule(t *testing.T) {
	e := newImportedLiftEnv(t)
	other := insertTestSegment(t, e.h.DB.Pool, e.userID, TestSegmentOpts{Track: testCourseNear})
	t.Cleanup(func() { _, _ = e.h.DB.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id=$1", other) })
	version := segmentCurrentVersionID(t, e.h.DB.Pool, e.drawn)
	e.exec(t, `UPDATE segment_versions SET eligibility_allowed_predicates_set=segment_id=$1,eligibility_allowed_predicates='{"sport":"running"}' WHERE segment_id IN ($1,$2)`, e.drawn, other)
	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(original)
	if err := MatchActivitySegments(t.Context(), e.h.DB, e.activityID, e.userID); err != nil {
		t.Fatal(err)
	}
	if len(e.efforts(t, e.drawn)) != 0 || len(e.efforts(t, other)) != 1 || !strings.Contains(logs.String(), version) {
		t.Fatalf("malformed version was not isolated: %s", logs.String())
	}
}
