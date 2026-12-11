package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// recordTx is a pgx.Tx that records the SQL it receives and answers every
// read with no rows.
type recordTx struct {
	pgx.Tx
	sql []string
}

func (r *recordTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	r.sql = append(r.sql, sql)
	return emptyRows{}, nil
}

func (r *recordTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	r.sql = append(r.sql, sql)
	return errRow{pgx.ErrNoRows}
}

func (r *recordTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	r.sql = append(r.sql, sql)
	return pgconn.CommandTag{}, nil
}

func TestSchemaTx(t *testing.T) {
	ctx := context.Background()
	full := valueSchema{Decisions: true, DeviceRules: true, CheckCache: true, AutoCorrection: true, StreamsRev: true, StreamTimeRange: true}
	if !full.complete() || len(full.missing()) != 0 {
		t.Fatalf("full schema: complete=%t missing=%v", full.complete(), full.missing())
	}
	reads := []string{
		`SELECT metric FROM activity_value_decisions WHERE activity_id = $1`,
		`SELECT metric, policy FROM device_value_rules WHERE device_id = $1`,
		`SELECT input_hash, result FROM activity_value_check_cache WHERE activity_id = $1`,
		`SELECT enable_value_auto_correction FROM user_enrichment_settings WHERE user_id = $1`,
		`SELECT streams_rev, COALESCE(stream_time_rev = streams_rev, false), stream_time_min, stream_time_max FROM activities WHERE id = $1`,
	}
	withStreamsRev := `SELECT a.streams_rev, a.started_at FROM activities a WHERE a.id = $1`

	t.Run("complete schema passes every read through", func(t *testing.T) {
		in := &recordTx{}
		tx := newSchemaTx(in, full)
		for _, q := range append(reads, withStreamsRev) {
			_, _ = tx.Query(ctx, q)
			_ = tx.QueryRow(ctx, q).Scan()
		}
		if len(in.sql) != 2*(len(reads)+1) || in.sql[len(in.sql)-1] != withStreamsRev {
			t.Fatalf("forwarded %d queries: %v", len(in.sql), in.sql)
		}
	})

	t.Run("missing parts read as empty", func(t *testing.T) {
		in := &recordTx{}
		s := valueSchema{}
		if s.complete() || len(s.missing()) != 5 {
			t.Fatalf("empty schema: complete=%t missing=%v", s.complete(), s.missing())
		}
		tx := newSchemaTx(in, s)
		for _, q := range reads {
			rows, err := tx.Query(ctx, q)
			if err != nil || rows.Next() {
				t.Fatalf("query %q: rows or error %v", q, err)
			}
			rows.Close()
			if err := tx.QueryRow(ctx, q).Scan(); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("query row %q: %v, want no rows", q, err)
			}
		}
		if len(in.sql) != 0 {
			t.Fatalf("missing tables reached the server: %v", in.sql)
		}
		_, _ = tx.Query(ctx, withStreamsRev)
		if len(in.sql) != 1 || strings.Contains(in.sql[0], "streams_rev") || !strings.Contains(in.sql[0], "0::bigint") {
			t.Fatalf("streams_rev not rewritten: %v", in.sql)
		}
	})

	t.Run("writes are refused", func(t *testing.T) {
		in := &recordTx{}
		tx := newSchemaTx(in, full)
		if _, err := tx.Exec(ctx, `UPDATE activities SET distance_m = 1`); !errors.Is(err, errCalibrationWrite) {
			t.Fatalf("exec: %v", err)
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"activities"}, nil, nil); !errors.Is(err, errCalibrationWrite) {
			t.Fatalf("copy: %v", err)
		}
		if _, err := tx.SendBatch(ctx, &pgx.Batch{}).Exec(); !errors.Is(err, errCalibrationWrite) {
			t.Fatalf("batch: %v", err)
		}
		if _, err := tx.Begin(ctx); !errors.Is(err, errCalibrationWrite) {
			t.Fatalf("savepoint: %v", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('max_parallel_workers_per_gather', $1, false)`, "2"); !errors.Is(err, errCalibrationWrite) {
			t.Fatalf("session setting: %v", err)
		}
		if len(in.sql) != 0 {
			t.Fatalf("write reached the server: %v", in.sql)
		}
	})

	t.Run("transaction-local planner setting passes", func(t *testing.T) {
		in := &recordTx{}
		tx := newSchemaTx(in, full)
		if _, err := tx.Exec(ctx, localSettingSQL, "2"); err != nil {
			t.Fatalf("exec: %v", err)
		}
		if len(in.sql) != 1 || in.sql[0] != localSettingSQL {
			t.Fatalf("sql %v", in.sql)
		}
	})
}
