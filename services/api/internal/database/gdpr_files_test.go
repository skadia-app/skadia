package database

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestPurgeDeletedUsersReportsStorageFailure(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	a, b := gdprResumeFixture(t, pool, true), gdprResumeFixture(t, pool, true)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at=now()-interval '31 days' WHERE id IN ($1,$2)`, a, b); err != nil {
		t.Fatal(err)
	}
	var first, second string
	err := db.PurgeDeletedUsers(t.Context(), func(_ context.Context, id string) error {
		if id != a && id != b {
			return nil
		}
		if first == "" {
			first = id
			return errors.New("sample/private.fit")
		}
		second = id
		return nil
	})
	if err == nil || strings.Contains(err.Error(), "private.fit") {
		t.Fatalf("scheduled result: %v", err)
	}
	if first == "" || second == "" || userExists(t, pool, second) {
		t.Fatal("the second purge did not finish")
	}
	assertPurgeStopped(t, pool, first)
	_, msg := gdprPurgeJobStatus(t, t.Context(), db, first)
	var audit string
	if err := pool.QueryRow(t.Context(), `SELECT details->>'error' FROM auth_audit_log WHERE details->>'user_id'=$1 AND event_type='gdpr_purge_failed'`, first).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if msg != audit || strings.Contains(msg, "private.fit") || !strings.Contains(err.Error(), msg) {
		t.Fatalf("task %v, job %q, audit %q", err, msg, audit)
	}
	if err := db.PurgeDeletedUsers(t.Context(), nil); err != nil || userExists(t, pool, first) {
		t.Fatalf("retry: %v", err)
	}
}

func TestPurgeChecksFilesAfterCleanup(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	user := gdprResumeFixture(t, pool, true)
	err := db.DeleteUserData(t.Context(), user, func(ctx context.Context, id string) error {
		_, err := pool.Exec(ctx, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES($1,'local',$2,'activity','late.fit','application/octet-stream',1)`, id, id+"/late.fit")
		return err
	})
	if err == nil {
		t.Fatal("purge completed with a new file")
	}
	assertPurgeStopped(t, pool, user)
	if err := db.PurgeDeletedUsers(t.Context(), func(ctx context.Context, id string) error {
		tag, err := pool.Exec(ctx, `DELETE FROM user_files WHERE user_id=$1`, id)
		if id == user && tag.RowsAffected() != 1 {
			t.Error("expected a registered file")
		}
		return err
	}); err != nil || userExists(t, pool, user) {
		t.Fatalf("retry: %v", err)
	}
}

func TestPurgeCandidateReadFailure(t *testing.T) {
	db := &DB{Pool: testdb.OpenFailing(t, "SELECT id FROM users WHERE deleted_at IS NOT NULL")}
	if err := db.PurgeDeletedUsers(t.Context(), nil); err == nil {
		t.Fatal("expected selection failure")
	}
}

func TestPurgeStorageSummary(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	user := gdprResumeFixture(t, pool, true)
	reason := PurgeStorageError{"local library", "files not removed", 2}
	err := db.DeleteUserData(t.Context(), user, func(context.Context, string) error { return reason })
	if !errors.Is(err, reason) {
		t.Fatalf("failure: %v", err)
	}
	assertPurgeStopped(t, pool, user)
	if _, msg := gdprPurgeJobStatus(t, t.Context(), db, user); msg != reason.Error() {
		t.Fatal(msg)
	}
}

func TestPurgeDeletedUsersGroupsFailures(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	a, b := gdprResumeFixture(t, pool, true), gdprResumeFixture(t, pool, true)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at=now()-interval '31 days' WHERE id IN ($1,$2)`, a, b); err != nil {
		t.Fatal(err)
	}
	err := db.PurgeDeletedUsers(t.Context(), func(_ context.Context, id string) error {
		if id == a {
			return PurgeFailures{{"S3 activity", "files still present", 2}, {"file registry", "update failure", 1}}
		}
		if id == b {
			return PurgeStorageError{"S3 activity", "files still present", 3}
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "See the log") || !strings.Contains(err.Error(), "2 account purges failed") || !strings.Contains(err.Error(), "S3 activity: 5 files still present") || !strings.Contains(err.Error(), "file registry: 1 update failure") {
		t.Fatalf("summary: %v", err)
	}
}

func TestPurgeAccountLog(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{true: "stopped", false: "failed"}[stop], func(t *testing.T) {
			pool := testdb.Open(t)
			db := &DB{Pool: pool}
			id := gdprResumeFixture(t, pool, true)
			if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at=now()-interval '31 days' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var buf bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			defer slog.SetDefault(previous)
			err := db.PurgeDeletedUsers(ctx, func(context.Context, string) error {
				if stop {
					cancel()
					return ctx.Err()
				}
				return PurgeStorageError{"local library", "marker write failure", 1}
			})
			if err == nil || strings.Contains(err.Error(), id) {
				t.Fatalf("task result: %v", err)
			}
			_, msg := gdprPurgeJobStatus(t, t.Context(), db, id)
			if strings.Contains(msg, id) {
				t.Error("account in job error")
			}
			what, reason := "GDPR purge incomplete", "marker write failure"
			if stop {
				what, reason = "GDPR purge stopped", "canceled"
			}
			for line := range strings.SplitSeq(buf.String(), "\n") {
				if strings.Contains(line, what) && strings.Contains(line, "user_id="+id) && strings.Contains(line, "reason=") && strings.Contains(line, reason) {
					return
				}
			}
			t.Fatalf("missing account and reason in %s", buf.String())
		})
	}
}

func TestPurgeRouteLog(t *testing.T) {
	for _, table := range []string{"route_photos", "planned_routes"} {
		t.Run(table, func(t *testing.T) {
			pool := testdb.OpenFailing(t, "DELETE FROM "+table+" WHERE")
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			const id = "00000000-0000-4000-8000-000000000123"
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			defer slog.SetDefault(old)
			_ = deleteUserRouteDependentsTx(t.Context(), tx, id, func(string, string) {})
			if !strings.Contains(log.String(), "delete "+table+" failed") || !strings.Contains(log.String(), "user_id="+id) || !strings.Contains(log.String(), "reason=canceled") || strings.Contains(log.String(), "error=") {
				t.Fatal(log.String())
			}
		})
	}
}

func TestPurgeStopsWhenSegmentVersionsCannotBeTransferred(t *testing.T) {
	pool := testdb.OpenFailing(t, "UPDATE segment_versions")
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var phases []string
	var detail string
	err = deleteUserDependentsTx(t.Context(), tx, "00000000-0000-4000-8000-000000000123", func(phase, msg string) {
		phases = append(phases, phase)
		detail = msg
	})
	if err == nil || errors.Unwrap(err) == nil || detail != errors.Unwrap(err).Error() {
		t.Fatalf("failure detail %q, error %v", detail, err)
	}
	if err == nil || !slices.Equal(phases, []string{"phase2_segment_versions"}) {
		t.Fatalf("err=%v, recorded phases=%v", err, phases)
	}
}

// Nothing fills or reads heatmap_trail_matches. The purge removes rows left in
// it and goes on in a database that no longer has the table. Any other failure
// of the delete ends the purge.
func TestPurgeHandlesTrailMatchesWithAndWithoutTheTable(t *testing.T) {
	pool := testdb.Open(t)
	userID := gdprResumeFixture(t, pool, false)
	const failed = "phase2_heatmap_trail_matches"
	for name, tc := range map[string]struct {
		prepare string
		phases  []string
	}{
		"rows left":    {prepare: `INSERT INTO heatmap_trail_matches (user_id, way_id) VALUES ($1, 1)`},
		"table gone":   {prepare: `DROP TABLE heatmap_trail_matches`},
		"delete fails": {prepare: `ALTER TABLE heatmap_trail_matches RENAME COLUMN user_id TO account_id`, phases: []string{failed}},
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			var args []any
			if strings.Contains(tc.prepare, "$1") {
				args = []any{userID}
			}
			if _, err := tx.Exec(t.Context(), tc.prepare, args...); err != nil {
				t.Fatal(err)
			}
			var phases []string
			err = deleteUserDependentsTx(t.Context(), tx, userID, func(phase, _ string) { phases = append(phases, phase) })
			if (err != nil) != (tc.phases != nil) || !slices.Equal(phases, tc.phases) {
				t.Fatalf("error %v, recorded phases %v, want %v", err, phases, tc.phases)
			}
			// The account row is deleted after this step, in the same transaction.
			// A statement that failed outside a savepoint would have aborted it.
			var usable bool
			if err := tx.QueryRow(t.Context(), `SELECT true`).Scan(&usable); err != nil {
				t.Fatalf("transaction after the step: %v", err)
			}
			if name != "rows left" {
				return
			}
			var left int
			if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM heatmap_trail_matches WHERE user_id = $1`, userID).Scan(&left); err != nil || left != 0 {
				t.Errorf("%d rows of the account left, error %v", left, err)
			}
		})
	}
}
