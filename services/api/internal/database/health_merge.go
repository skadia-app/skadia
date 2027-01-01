package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrIncompleteSleep = errors.New("sleep requires a complete window or an existing night")
	// ErrOtherSleep marks a sleep that would replace a different one of its day
	// or repeat one that is stored under a neighbouring day.
	ErrOtherSleep     = errors.New("another sleep is stored")
	ErrHealthConflict = errors.New("existing health metric requires explicit override")
)

type healthWriter interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// healthMetadata builds the provenance that merge_health_metrics compares.
func healthMetadata(source string, o *model.HealthOrigin) map[string]any {
	reading := map[string]any{}
	if !o.ObservedAt.IsZero() {
		reading["at"] = o.ObservedAt.UnixMicro()
	}
	if o.ExportState != "" {
		reading["export"] = o.ExportState
	}
	if o.ExportFile != "" {
		reading["pos"] = []any{o.ExportFile, o.ExportRecord}
	}
	meta := map[string]any{"all": reading}
	for _, field := range o.Provisional {
		meta[field] = map[string]any{"provisional": true}
	}
	if o.FITOffsetSeconds != nil {
		meta["fit_offset"] = *o.FITOffsetSeconds
	}
	if o.DateOnly || source == "mobile" || model.IsManualSource(source) {
		// An explicit false tells an exact time from the dates that earlier
		// versions stored at a fixed hour.
		meta["date_only"] = o.DateOnly
	}
	if o.MeasurementKey != "" {
		meta["key"] = o.MeasurementKey
	}
	return meta
}

// Construct statements once from fixed column lists. The database merges
// values and their provenance together while holding the conflict lock.
type healthStatement struct {
	table        string
	upsert       string
	check        string
	checkPartial string
	partial      string
	// The two writes for values that a program outside of Skadia sends.
	programUpsert  string
	programPartial string
	assigned       string // all columns but the key
}

func (s healthStatement) upsertFor(o *model.HealthOrigin) string {
	if o.ByProgram {
		return s.programUpsert
	}
	return s.upsert
}

func (s healthStatement) partialFor(o *model.HealthOrigin) string {
	if o.ByProgram {
		return s.programPartial
	}
	return s.partial
}

func newHealthStatement(table, columns string) healthStatement {
	fields := sqlColumnNames(columns)
	fields = append(fields, "metric_meta")
	assignments := strings.Join(fields[2:], ", ")
	merge := func(candidate string) string {
		return fmt.Sprintf(`(%s) = (SELECT %s FROM jsonb_populate_record(NULL::%s,
    merge_health_metrics(to_jsonb(current_row), %s)) AS merged)`, assignments, assignments, table, candidate)
	}
	// Runs on the locked row, so nothing can be stored between check and change.
	allowed := func(candidate string) string {
		return fmt.Sprintf("health_program_entry(to_jsonb(current_row), %s)", candidate)
	}
	// The detour gives submitted values the types, and thereby the precision
	// and notation, of the columns they are compared with.
	typedPatch := func(param string) string {
		return fmt.Sprintf("to_jsonb(jsonb_populate_record(NULL::%s, %s::jsonb))", table, param)
	}
	patch := typedPatch("$3")
	// The second column describes what became of the submitted fields, see
	// healthOutcome.
	returning := func(candidate string) string {
		return fmt.Sprintf(` RETURNING (to_jsonb(current_row) - 'metric_meta') || jsonb_build_object('extra_data',current_row.extra_data::text),
    (SELECT jsonb_build_object(
         'not_stored', jsonb_agg(k ORDER BY k) FILTER (WHERE v IS DISTINCT FROM once.stored->k),
         'changed', jsonb_agg(k ORDER BY k) FILTER (WHERE once.stored->k IS DISTINCT FROM COALESCE(once.previous->k, 'null')))
       FROM (SELECT to_jsonb(current_row) AS stored, to_jsonb(old) AS previous OFFSET 0) AS once, jsonb_each(%s) AS offered(k,v)
      WHERE v <> 'null' AND k NOT IN ('source_type','metric_meta','title','time_of_day','created_at'))`, candidate)
	}
	list := strings.Join(fields, ", ")
	// Both paths type the input and merge it into an empty row. On a
	// conflict the typed result of that merge is the candidate, just as
	// EXCLUDED is in the INSERT.
	input := fmt.Sprintf(`WITH input AS (SELECT %[2]s FROM %[1]s WHERE false UNION ALL SELECT %[3]s)
`, table, list, sqlParameters(1, len(fields)))
	candidate := fmt.Sprintf(`jsonb_populate_record(NULL::%s,
    (SELECT merge_health_metrics('{}', to_jsonb(input)) FROM input))`, table)
	upsert := func(merge string) string {
		return input + fmt.Sprintf(` INSERT INTO %s AS current_row (%s)
 SELECT %s FROM %s
 ON CONFLICT (user_id,%s) DO UPDATE SET %s`, table, list, list, candidate, fields[1], merge) + returning("(SELECT to_jsonb(input) FROM input)")
	}
	partial := func(merge string) string {
		return fmt.Sprintf("UPDATE %s AS current_row SET %s WHERE user_id=$1 AND %s=$2", table, merge, fields[1]) + returning(patch)
	}
	return healthStatement{
		table:    table,
		assigned: assignments,
		check: input + fmt.Sprintf(`SELECT CASE WHEN stored.user_id IS NULL THEN proposed.user_id IS NOT NULL
            ELSE merge_health_metrics(to_jsonb(stored), to_jsonb(proposed)) IS NOT NULL END
          FROM %s proposed LEFT JOIN %s stored USING (user_id, %s)`, candidate, table, fields[1]),
		checkPartial:   "SELECT merge_health_metrics($1::jsonb, " + typedPatch("$2") + ") IS NOT NULL",
		upsert:         upsert(merge("to_jsonb(EXCLUDED)")),
		partial:        partial(merge(patch)),
		programUpsert:  upsert(merge(allowed("to_jsonb(EXCLUDED)"))),
		programPartial: partial(merge(allowed(patch))),
	}
}

func healthMergeError(err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "P4001" {
		return ErrHealthConflict
	}
	return err
}

func checkHealthMerge(ctx context.Context, tx pgx.Tx, query string, args ...any) error {
	// Only a conflict matters. Never return the merged values to the caller.
	return healthMergeError(tx.QueryRow(ctx, query, args...).Scan(nil))
}

// healthOutcome describes a write for the fields it offered, see
// model.HealthOrigin.
type healthOutcome struct {
	NotStored []string `json:"not_stored"`
	Changed   []string `json:"changed"`
}

// writeHealth runs a merge statement. An entry by a person receives the stored
// row, so the caller can show the values that count.
func writeHealth(ctx context.Context, q healthWriter, query, source string, origin *model.HealthOrigin, record any, args ...any) error {
	raw, err := mergeHealth(ctx, q, query, origin, args...)
	if err == nil && model.IsManualSource(source) {
		err = json.Unmarshal(raw, record)
	}
	return err
}

// mergeHealth runs a merge statement and returns the stored row as JSON.
func mergeHealth(ctx context.Context, q healthWriter, query string, origin *model.HealthOrigin, args ...any) ([]byte, error) {
	var raw []byte
	var outcome healthOutcome
	if err := q.QueryRow(ctx, query, args...).Scan(&raw, &outcome); err != nil {
		return nil, healthMergeError(err)
	}
	if origin != nil {
		origin.NotStored, origin.Changed = outcome.NotStored, outcome.Changed
	}
	return raw, nil
}

// healthPatch is the JSON form of a partial sleep record with its provenance.
func healthPatch(s *model.HealthSleep) (map[string]any, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	var patch map[string]any
	if err := json.Unmarshal(raw, &patch); err != nil {
		return nil, err
	}
	delete(patch, "sleep_start_utc")
	delete(patch, "sleep_end_utc")
	delete(patch, "created_at")
	patch["metric_meta"] = healthMetadata(s.SourceType, &s.Origin)
	return patch, nil
}

// UpsertMobileSleep accepts a stage-only first reading. The two mandatory
// timestamps retain the legacy UTC midnight fallback only on insert. Keep
// placeholders at mobile priority, even for an explicit stage override.
func (db *DB) UpsertMobileSleep(ctx context.Context, s *model.HealthSleep) error {
	if s.SleepStartUTC != nil && s.SleepEndUTC != nil {
		return db.UpsertHealthSleep(ctx, s)
	}
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockSleep(ctx, tx, s.UserID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO health_sleep
		    (user_id,calendar_date,sleep_start_utc,sleep_end_utc,source_type,metric_meta)
		    VALUES ($1,$2,$2::date::timestamp AT TIME ZONE 'UTC',$2::date::timestamp AT TIME ZONE 'UTC',
		            'mobile','{"sleep_start_utc":{"source":"mobile","placeholder":true}}')
		    ON CONFLICT (user_id,calendar_date) DO NOTHING`, s.UserID, s.CalendarDate)
		if err != nil {
			return err
		}
		if err := writePartialSleep(ctx, tx, s); err != nil {
			return err
		}
		// One end of the night alone does not describe it.
		if s.SleepStartUTC != nil {
			s.Origin.NotStored = append(s.Origin.NotStored, "sleep_start_utc")
		}
		if s.SleepEndUTC != nil {
			s.Origin.NotStored = append(s.Origin.NotStored, "sleep_end_utc")
		}
		return nil
	})
}

func writePartialSleep(ctx context.Context, tx pgx.Tx, s *model.HealthSleep) error {
	patch, err := healthPatch(s)
	if err != nil {
		return err
	}
	return writeHealth(ctx, tx, sleepStatement.partialFor(&s.Origin), s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, patch)
}

// withOrigin completes the JSON form of a row that moves into another one.
// Values stored before sources were recorded would otherwise pass as new.
const withOrigin = ` || CASE WHEN metric_meta IS NULL THEN '{"metric_meta":{"all":{"legacy":true}}}'::jsonb ELSE '{}' END`

// reconcileMeasurement moves the rows under which earlier imports stored the
// same measurement to its present time. It finds them by the key of the
// measurement or the one that earlier versions gave it. Rows without a key are
// found by the legacy time and the predicate match on the values ($5 and up).
// Independently recorded measurements are never candidates. If the account corrected
// or confirmed the measurement, that row stays and the result is ErrHealthConflict.
// Table and predicate come exclusively from fixed text.
func reconcileMeasurement(ctx context.Context, tx pgx.Tx, statement healthStatement, uid, source string, at time.Time, o model.HealthOrigin, match string, values ...any) error {
	if o.MeasurementKey == "" || source != "garmin" {
		return nil
	}
	table := statement.table
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, uid+":"+table+":"+o.MeasurementKey); err != nil {
		return err
	}
	// Two readings of the same local time are at most 26 hours apart. The
	// bounds let the search use the index.
	const around = ` WHERE user_id=$1 AND measured_at_utc BETWEEN $2::timestamptz - interval '2 days' AND $2::timestamptz + interval '2 days'`
	const near = around + ` AND source_type='garmin'`
	var confirmed bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+table+around+" AND measured_at_utc<>$2 AND metric_meta->>'key' IN ($3,$4) AND source_type=ANY($5))",
		uid, at, o.MeasurementKey, o.LegacyKey, []string{model.ManualSource(false), model.ManualSource(true)}).Scan(&confirmed); err != nil {
		return err
	}
	if confirmed {
		return ErrHealthConflict
	}
	if o.LegacyKey != "" {
		if _, err := tx.Exec(ctx, "UPDATE "+table+" SET metric_meta=jsonb_set(metric_meta,'{key}',to_jsonb($3::text))"+near+
			" AND metric_meta->>'key'=$4", uid, at, o.MeasurementKey, o.LegacyKey); err != nil {
			return err
		}
	}
	where := near + ` AND measured_at_utc<>$2
        AND (metric_meta->>'key'=$3 OR (metric_meta IS NULL AND measured_at_utc=$4 AND ` + match + `))`
	args := append([]any{uid, at, o.MeasurementKey, o.LegacyAt}, values...)
	// Several rows can be the same measurement. One moves, the others join it.
	_, err := tx.Exec(ctx, "UPDATE "+table+" SET measured_at_utc=$2 WHERE user_id=$1 AND measured_at_utc=(SELECT min(measured_at_utc) FROM "+table+where+
		") AND NOT EXISTS(SELECT 1 FROM "+table+" WHERE user_id=$1 AND measured_at_utc=$2)", args...)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		return ErrHealthConflict
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, "DELETE FROM "+table+" AS prior"+where+" RETURNING to_jsonb(prior)"+withOrigin, args...)
	if err != nil {
		return err
	}
	previous, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil || len(previous) == 0 {
		return err
	}
	var owner string
	if err := tx.QueryRow(ctx, "SELECT source_type FROM "+table+" WHERE user_id=$1 AND measured_at_utc=$2 FOR UPDATE", uid, at).Scan(&owner); err != nil {
		return err
	}
	if model.IsManualSource(owner) {
		return ErrHealthConflict
	}
	// The newer state counts, like for every other write. Any conflict rolls the
	// deletion back with the upsert.
	for _, patch := range previous {
		if err := writeHealth(ctx, tx, statement.partial, "garmin", nil, nil, uid, at, patch); err != nil {
			return err
		}
	}
	return nil
}
