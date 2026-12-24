package database

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// activity_streams and segment_efforts have no foreign key to activities:
// triggers keep their rows in step (migration activity_hypertable_rows). These
// tests hold them to what the foreign keys guaranteed.

func hypertableRowsFixture(t *testing.T, pool *pgxpool.Pool, activities int) (userID string, ids []string) {
	t.Helper()
	userID = uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, registration_source)
		VALUES ($1::uuid, 'hypertable_rows_' || $1::text, 'test')`, userID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM counting_changes WHERE user_id = $1`, userID)
	})
	for i := range activities {
		id := uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, started_at, sport_type)
			VALUES ($1, $2, timestamptz '2026-05-01 08:00Z' + $3 * interval '7 days', 'cycling')`, id, userID, i); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return userID, ids
}

func isMissingActivity(err error, table string) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23503" && pgErr.ConstraintName == table+"_activity_id_fkey"
}

func TestRowsOfUnknownActivityAreRefused(t *testing.T) {
	pool := testdb.Open(t)
	_, ids := hypertableRowsFixture(t, pool, 1)
	at := time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)
	unknown := uuid.NewString()
	copyRows := func(ids ...string) error {
		var rows [][]any
		for i, id := range ids {
			rows = append(rows, []any{id, at.Add(time.Duration(i) * 7 * 24 * time.Hour)})
		}
		_, err := pool.CopyFrom(t.Context(), pgx.Identifier{"activity_streams"}, []string{"activity_id", "time"}, pgx.CopyFromRows(rows))
		return err
	}
	if err := copyRows(ids[0], ids[0]); err != nil {
		t.Fatalf("copy of known rows: %v", err)
	}
	if err := copyRows(ids[0], unknown); !isMissingActivity(err, "activity_streams") {
		t.Errorf("copy with an unknown activity = %v, want a foreign key violation", err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO activity_streams (activity_id, time) VALUES ($1, $2)`, unknown, at); !isMissingActivity(err, "activity_streams") {
		t.Errorf("insert with an unknown activity = %v, want a foreign key violation", err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE activity_streams SET activity_id = $2 WHERE activity_id = $1`, ids[0], unknown); !isMissingActivity(err, "activity_streams") {
		t.Errorf("update to an unknown activity = %v, want a foreign key violation", err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET id = $2 WHERE id = $1`, ids[0], unknown); err == nil {
		t.Error("the ID of an activity with stored rows changed")
	}
	var stored int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, ids[0]).Scan(&stored); err != nil || stored != 2 {
		t.Errorf("%d stored rows, error %v; want the two of the first copy", stored, err)
	}
}

// A delete that meets an uncommitted insert of stream rows waits for it and
// takes these rows along. An insert that meets an uncommitted delete waits and
// is refused.
func TestActivityDeleteAndStreamInsertAtOnce(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	const insert = `INSERT INTO activity_streams (activity_id, time) VALUES ($1, '2026-05-01 08:00Z')`
	for _, insertFirst := range []bool{true, false} {
		userID, ids := hypertableRowsFixture(t, pool, 1)
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
		first := insert
		if !insertFirst {
			first = `DELETE FROM activities WHERE id = $1`
		}
		if _, err := tx.Exec(t.Context(), first, ids[0]); err != nil {
			t.Fatal(err)
		}
		pid := testdb.BackendPID(t, t.Context(), tx)
		second := make(chan error, 1)
		go func() {
			if insertFirst {
				second <- db.DeleteActivity(t.Context(), userID, ids[0])
				return
			}
			_, err := pool.Exec(t.Context(), insert, ids[0])
			second <- err
		}()
		waitUntilBlocked(t, pool, pid, "")
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-second; insertFirst && err != nil || !insertFirst && !isMissingActivity(err, "activity_streams") {
			t.Errorf("insert first = %v: the waiting statement returned %v", insertFirst, err)
		}
		var left int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, ids[0]).Scan(&left); err != nil || left != 0 {
			t.Errorf("insert first = %v: %d stream rows without an activity, error %v", insertFirst, left, err)
		}
	}
}

// The work of a delete must not grow with activities times chunks: the rows of
// the hypertables go with one trigger call per statement, and no internal
// trigger of activities belongs to a chunk.
func TestActivityDeleteRunsOncePerStatementForHypertables(t *testing.T) {
	pool := testdb.Open(t)
	const activities = 6
	userID, ids := hypertableRowsFixture(t, pool, activities) // one chunk each
	if _, err := pool.Exec(t.Context(), `INSERT INTO activity_streams (activity_id, time)
		SELECT id, started_at FROM activities WHERE id = ANY($1::uuid[])`, ids); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`DELETE FROM activities WHERE user_id = $1`, `DELETE FROM users WHERE id = $1`} {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
		if err := configureAccountPurgeTx(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRow(t.Context(), `EXPLAIN (ANALYZE, FORMAT JSON) `+statement, userID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct {
			Triggers []struct {
				Name       string `json:"Trigger Name"`
				Constraint string `json:"Constraint Name"`
				Relation   string
				Calls      float64
			}
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("plan: %v", err)
		}
		calls := map[string]float64{}
		for _, trigger := range plans[0].Triggers {
			if trigger.Relation != "activities" {
				continue
			}
			calls[trigger.Name] = trigger.Calls
			if slices.ContainsFunc([]string{"activity_streams", "segment_efforts"}, func(table string) bool {
				return strings.Contains(trigger.Constraint, table)
			}) {
				t.Errorf("%s: %s runs %v times", statement, trigger.Constraint, trigger.Calls)
			}
		}
		if n := calls["activity_rows_delete"]; n != 1 || len(calls) < 10 {
			t.Errorf("%s: the rows were deleted in %v calls, want one; triggers seen: %d", statement, n, len(calls))
		}
		var left int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM activity_streams WHERE activity_id = ANY($1::uuid[])`, ids).Scan(&left); err != nil || left != 0 {
			t.Errorf("%s: %d stream rows left, error %v", statement, left, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// An installation can default to a stricter isolation level, under which the
// triggers refuse to delete activities. The deletes choose their own.
func TestDeletesWorkWithStricterDefaultIsolation(t *testing.T) {
	pool := testdb.Open(t)
	config := pool.Config()
	config.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	strict, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer strict.Close()
	db := &DB{Pool: strict}
	userID, ids := hypertableRowsFixture(t, pool, 2)
	if n, err := db.DeleteActivities(t.Context(), userID, ids[:1]); err != nil || n != 1 {
		t.Errorf("deleted %d activities, error %v; want 1", n, err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at = now() WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteUserData(t.Context(), userID, nil); err != nil {
		t.Errorf("purge of the account: %v", err)
	}
}
