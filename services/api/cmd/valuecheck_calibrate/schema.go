package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// valueSchema records which parts of the value-decision schema the
// database has. A database without them (one the value-decision migrations
// have not reached) is read as if it had them, empty: no decision rows, no
// device rules, no cached check result, the auto-correction setting at its
// default (on) and stream revision 0. The calibration never creates them.
type valueSchema struct {
	Decisions      bool // activity_value_decisions
	DeviceRules    bool // device_value_rules
	CheckCache     bool // activity_value_check_cache
	AutoCorrection bool // user_enrichment_settings.enable_value_auto_correction
	StreamsRev     bool // activities.streams_rev
	// StreamTimeRange: activities.stream_time_min/max/rev. Without them the
	// stream loads read as if no valid range were stored and run without a
	// time bound (same rows, slower planning); not part of complete().
	StreamTimeRange bool
}

func (s valueSchema) complete() bool {
	return s.Decisions && s.DeviceRules && s.CheckCache && s.AutoCorrection && s.StreamsRev
}

// missing lists the parts the database lacks.
func (s valueSchema) missing() []string {
	var out []string
	for _, p := range []struct {
		ok   bool
		name string
	}{
		{s.Decisions, "activity_value_decisions"},
		{s.DeviceRules, "device_value_rules"},
		{s.CheckCache, "activity_value_check_cache"},
		{s.AutoCorrection, "user_enrichment_settings.enable_value_auto_correction"},
		{s.StreamsRev, "activities.streams_rev"},
	} {
		if !p.ok {
			out = append(out, p.name)
		}
	}
	return out
}

func detectValueSchema(ctx context.Context, q database.Querier) (valueSchema, error) {
	var s valueSchema
	err := q.QueryRow(ctx, `
		SELECT to_regclass('activity_value_decisions') IS NOT NULL,
		       to_regclass('device_value_rules') IS NOT NULL,
		       to_regclass('activity_value_check_cache') IS NOT NULL,
		       EXISTS (SELECT 1 FROM information_schema.columns
		               WHERE table_schema = current_schema()
		                 AND table_name = 'user_enrichment_settings'
		                 AND column_name = 'enable_value_auto_correction'),
		       EXISTS (SELECT 1 FROM information_schema.columns
		               WHERE table_schema = current_schema()
		                 AND table_name = 'activities'
		                 AND column_name = 'streams_rev'),
		       EXISTS (SELECT 1 FROM information_schema.columns
		               WHERE table_schema = current_schema()
		                 AND table_name = 'activities'
		                 AND column_name = 'stream_time_rev')`).Scan(
		&s.Decisions, &s.DeviceRules, &s.CheckCache, &s.AutoCorrection, &s.StreamsRev, &s.StreamTimeRange)
	if err != nil {
		return s, fmt.Errorf("detect value schema: %w", err)
	}
	return s, nil
}

// errCalibrationWrite is returned for every write attempted through
// schemaTx; the calibration reads only.
var errCalibrationWrite = errors.New("valuecheck_calibrate: write refused (read-only tool)")

// schemaTx wraps a READ ONLY transaction for the production loaders: reads
// of a missing part of the value schema answer as if the part existed and
// were empty (see valueSchema), and every write is refused before it
// reaches the server.
type schemaTx struct {
	pgx.Tx
	s valueSchema
}

func newSchemaTx(tx pgx.Tx, s valueSchema) pgx.Tx {
	return schemaTx{Tx: tx, s: s}
}

// emptyRead reports whether sql reads a missing table or column whose
// absence means "no rows".
func (t schemaTx) emptyRead(sql string) bool {
	return (!t.s.Decisions && strings.Contains(sql, "activity_value_decisions")) ||
		(!t.s.DeviceRules && strings.Contains(sql, "device_value_rules")) ||
		(!t.s.CheckCache && strings.Contains(sql, "activity_value_check_cache")) ||
		(!t.s.AutoCorrection && strings.Contains(sql, "enable_value_auto_correction")) ||
		(!t.s.StreamTimeRange && strings.Contains(sql, "stream_time_rev"))
}

// rewrite replaces the stream revision of a database without it by 0.
func (t schemaTx) rewrite(sql string) string {
	if !t.s.StreamsRev {
		sql = strings.ReplaceAll(sql, "a.streams_rev", "0::bigint")
	}
	return sql
}

func (t schemaTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if t.emptyRead(sql) {
		return emptyRows{}, nil
	}
	return t.Tx.Query(ctx, t.rewrite(sql), args...)
}

func (t schemaTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if t.emptyRead(sql) {
		return errRow{pgx.ErrNoRows}
	}
	return t.Tx.QueryRow(ctx, t.rewrite(sql), args...)
}

// localSettingSQL is the only statement Exec passes on: the check loader
// restores a transaction-local planner setting with it. It changes no data
// and is allowed inside a READ ONLY transaction.
const localSettingSQL = `SELECT set_config('max_parallel_workers_per_gather', $1, true)`

func (t schemaTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == localSettingSQL {
		return t.Tx.Exec(ctx, sql, args...)
	}
	return pgconn.CommandTag{}, errCalibrationWrite
}

func (t schemaTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errCalibrationWrite
}

func (t schemaTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return errBatch{errCalibrationWrite}
}

func (t schemaTx) Begin(context.Context) (pgx.Tx, error) {
	return nil, errCalibrationWrite
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type emptyRows struct{}

func (emptyRows) Close()                                       {}
func (emptyRows) Err() error                                   { return nil }
func (emptyRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (emptyRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (emptyRows) Next() bool                                   { return false }
func (emptyRows) Scan(...any) error                            { return pgx.ErrNoRows }
func (emptyRows) Values() ([]any, error)                       { return nil, pgx.ErrNoRows }
func (emptyRows) RawValues() [][]byte                          { return nil }
func (emptyRows) Conn() *pgx.Conn                              { return nil }
func (emptyRows) TypeMap() *pgtype.Map                         { return nil }

type errBatch struct{ err error }

func (b errBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, b.err }
func (b errBatch) Query() (pgx.Rows, error)         { return nil, b.err }
func (b errBatch) QueryRow() pgx.Row                { return errRow{b.err} }
func (b errBatch) Close() error                     { return b.err }
func (b errBatch) Tx() pgx.Tx                       { return nil }
