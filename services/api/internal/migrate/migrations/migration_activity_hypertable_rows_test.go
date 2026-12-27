package migrations_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// storeStreams adds stream rows of the activities in three weekly chunks and
// compresses these chunks.
func (f *countingChangesFixture) storeStreams(activityIDs ...string) {
	f.t.Helper()
	f.exec(`INSERT INTO activity_streams (activity_id, time, heart_rate)
		SELECT id, timestamptz '1993-05-03 08:00Z' + week * interval '7 days' + n * interval '1 second', 120
		FROM unnest($1::uuid[]) id, generate_series(0, 2) week, generate_series(1, 50) n`, activityIDs)
	f.exec(`SELECT compress_chunk(c) FROM show_chunks('activity_streams', newer_than => timestamptz '1993-04-20', older_than => timestamptz '1993-06-10') c`)
}

func (f *countingChangesFixture) count(sql string, args ...any) (n int) {
	f.t.Helper()
	if err := f.tx.QueryRow(f.t.Context(), sql, args...).Scan(&n); err != nil {
		f.t.Fatalf("%.80s: %v", sql, err)
	}
	return n
}

// rows counts the stored rows of an activity in the two hypertables.
func (f *countingChangesFixture) rows(activityID string) [2]int {
	f.t.Helper()
	return [2]int{
		f.count(`SELECT count(*) FROM activity_streams WHERE activity_id = $1`, activityID),
		f.count(`SELECT count(*) FROM segment_efforts WHERE activity_id = $1`, activityID),
	}
}

// refused runs sql, which has to fail with the foreign key error of the table.
// The foreign key of a chunk has the name of the table's with a prefix.
func (f *countingChangesFixture) refused(constraint, sql string, args ...any) {
	f.t.Helper()
	f.exec(`SAVEPOINT refused`)
	_, err := f.tx.Exec(f.t.Context(), sql, args...)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pgErr.Code != "23503" || !strings.HasSuffix(pgErr.ConstraintName, constraint) {
		f.t.Errorf("%.80s: error %v, want a violation of %s", sql, err, constraint)
	}
	f.exec(`ROLLBACK TO refused`)
}

const strayStream = `INSERT INTO activity_streams (activity_id, time) VALUES (gen_random_uuid(), '1993-05-03 09:00Z')`

// Up, down and up again with stored rows, some of them compressed. Rows of an
// activity go with it and no row can name an unknown one, in every state.
func TestMigration_ActivityHypertableRows_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_hypertable_rows")
	for _, state := range []string{"up", "down", "up again"} {
		t.Run(state, func(t *testing.T) {
			f := newCountingChangesFixture(t)
			// The deleted activities share their chunks with the one that stays.
			third := uuid.NewString()
			f.exec(`INSERT INTO activities (id, user_id, started_at, sport_type) VALUES ($1, $2, '2026-05-01 08:00Z', 'cycling')`, third, f.user)
			f.storeStreams(f.first, f.second, third)
			segment := f.segmentRiddenBy(f.first)
			f.segmentRiddenBy(f.second)
			f.exec(`SET CONSTRAINTS ALL IMMEDIATE`)
			if state != "up" {
				f.exec(down)
			}
			if state == "up again" {
				f.exec(up)
			}
			if got := [][2]int{f.rows(f.first), f.rows(f.second)}; !slices.Equal(got, [][2]int{{150, 2}, {150, 2}}) {
				t.Fatalf("stored rows = %v", got)
			}
			var foreignKeys int
			if state == "down" {
				foreignKeys = 2
			}
			if n := f.count(`SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND confrelid = 'activities'::regclass
				AND conrelid IN ('activity_streams'::regclass, 'segment_efforts'::regclass)`); n != foreignKeys {
				t.Errorf("%d foreign keys of the hypertables, want %d", n, foreignKeys)
			}

			f.refused("activity_streams_activity_id_fkey", strayStream)
			f.changed()
			f.exec(`SET LOCAL plan_cache_mode = force_custom_plan`)
			f.exec(`DELETE FROM activities WHERE id = ANY($1::uuid[])`, []string{f.first, third})
			if got := [][2]int{f.rows(f.first), f.rows(third), f.rows(f.second)}; !slices.Equal(got, [][2]int{{0, 0}, {0, 0}, {150, 2}}) {
				t.Errorf("rows of the two deleted activities and the kept one = %v", got)
			}
			lo, hi := time.Date(1993, 4, 20, 0, 0, 0, 0, time.UTC), time.Date(1993, 6, 10, 0, 0, 0, 0, time.UTC)
			compressed := 0
			for _, c := range testdb.Chunks(t, t.Context(), f.tx, "activity_streams") {
				if !c.Overlaps(lo, hi) {
					continue
				}
				if c.Partial {
					t.Errorf("the delete decompressed rows in chunk %s", c.Name)
				} else if c.BatchTable != "" {
					compressed++
				}
			}
			if compressed != 3 {
				t.Errorf("%d fully compressed chunks after the delete, want 3", compressed)
			}
			if n := f.count(`SELECT count(*) FROM counting_changes WHERE user_id = $1 AND activity_id = $2 AND segment_ids = ARRAY[$3::uuid]`,
				f.user, f.first, segment); n != 1 {
				t.Errorf("the segment of the deleted activity is due %d times, want once", n)
			}
		})
	}
}

// Going back checks the stored rows, so it cannot hide a row without activity.
func TestMigration_ActivityHypertableRows_DownFindsStrayRows(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "activity_hypertable_rows")
	f := newCountingChangesFixture(t)
	f.exec(`SET LOCAL session_replication_role = replica`)
	f.exec(strayStream)
	f.exec(`SET LOCAL session_replication_role = origin`)
	f.exec(`SELECT compress_chunk(c) FROM show_chunks('activity_streams', newer_than => timestamptz '1993-04-20', older_than => timestamptz '1993-06-10') c`)
	f.refused("activity_streams_activity_id_fkey", down)
}

// refusedAsUnsupported runs sql, which has to fail because the triggers cannot
// keep the hypertables free of stray rows.
func (f *countingChangesFixture) refusedAsUnsupported(sql string, args ...any) {
	f.t.Helper()
	f.exec(`SAVEPOINT refused`)
	_, err := f.tx.Exec(f.t.Context(), sql, args...)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "0A000" {
		f.t.Errorf("%.80s: error %v, want feature_not_supported", sql, err)
	}
	f.exec(`ROLLBACK TO refused`)
}

// Under these levels a delete does not see rows stored since the transaction
// began and would leave them behind.
func TestMigration_ActivityHypertableRows_RefusesStricterIsolation(t *testing.T) {
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			f := newCountingChangesFixtureTx(t, pgx.TxOptions{IsoLevel: level})
			f.refusedAsUnsupported(`DELETE FROM activities WHERE id = $1`, f.first)
			f.exec(`DELETE FROM activities WHERE id = gen_random_uuid()`)
		})
	}
}

func TestMigration_ActivityHypertableRows_RefusesTruncate(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.exec(`SET LOCAL lock_timeout = '20s'`)
	f.refusedAsUnsupported(`TRUNCATE activities CASCADE`)
}

// Requests delete activities under a role that cannot write the hypertables.
func TestMigration_ActivityHypertableRows_DeleteAsRequestRole(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.storeStreams(f.first, f.second)
	f.segmentRiddenBy(f.first)
	var role string
	if err := f.tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	f.exec(`SELECT set_config('app.current_user_id', $1, true)`, f.user)
	f.exec(`SET LOCAL ROLE ` + pgx.Identifier{role}.Sanitize())
	f.exec(`DELETE FROM activities WHERE id = $1`, f.first)
	f.exec(`RESET ROLE`)
	if got := [][2]int{f.rows(f.first), f.rows(f.second)}; !slices.Equal(got, [][2]int{{0, 0}, {150, 0}}) {
		t.Errorf("rows of the deleted and the kept activity = %v", got)
	}
}

// A foreign key of a hypertable to activities is repeated on each chunk, and
// each repetition runs a statement for every deleted activity. Use the triggers
// of this migration for further hypertables.
func TestMigration_ActivityHypertableRows_NoForeignKeyPerChunk(t *testing.T) {
	f := newCountingChangesFixture(t)
	f.storeStreams(f.first, f.second)
	f.segmentRiddenBy(f.first)
	rows, err := f.tx.Query(t.Context(), `
		SELECT conrelid::regclass::text || '.' || conname FROM pg_constraint c
		JOIN pg_class r ON r.oid = c.conrelid JOIN pg_namespace n ON n.oid = r.relnamespace
		WHERE c.contype = 'f' AND c.confrelid = 'activities'::regclass
		  AND (n.nspname = '_timescaledb_internal'
		       OR EXISTS (SELECT FROM timescaledb_information.hypertables h
		                  WHERE h.hypertable_schema = n.nspname AND h.hypertable_name = r.relname))`)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(found) > 0 {
		t.Errorf("foreign keys of hypertables to activities: %v, error %v", found, err)
	}
}
