package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrIncompleteSleep = errors.New("sleep requires a complete window or an existing night")
	ErrHealthConflict  = errors.New("existing health metric requires explicit override")
)

type healthWriter interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// healthMetadata builds the provenance that merge_health_metrics compares.
func healthMetadata(source, day string, o *model.HealthOrigin) map[string]any {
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
	if source == "garmin" && o.ExportState != "" && day >= o.ExportState {
		// The day was still running when the export was made.
		for _, field := range []string{"resting_heart_rate", "resting_heart_rate_7d_avg"} {
			meta[field] = map[string]any{"provisional": true}
		}
	}
	if o.FITOffsetSeconds != nil {
		meta["fit_offset"] = *o.FITOffsetSeconds
	}
	if o.DateOnly || enteredByHand(source) {
		// An explicit false tells an exact time from the dates that earlier
		// versions stored at a fixed hour.
		meta["date_only"] = o.DateOnly
	}
	if o.MeasurementKey != "" {
		meta["key"] = o.MeasurementKey
	}
	return meta
}

func enteredByHand(source string) bool {
	return source == "mobile" || source == "manual" || source == "manual_override"
}

// Construct statements once from fixed column lists. The database merges
// values and their provenance together while holding the conflict lock.
type healthStatement struct {
	upsert  string
	partial string
}

func newHealthStatement(table, columns string) healthStatement {
	fields := strings.Fields(strings.ReplaceAll(columns, ",", " "))
	fields = append(fields, "metric_meta")
	assignments := strings.Join(fields[2:], ", ")
	args := make([]string, len(fields))
	for i := range args {
		args[i] = fmt.Sprintf("$%d", i+1)
	}
	merge := func(candidate string) string {
		return fmt.Sprintf(`(%s) = (SELECT %s FROM jsonb_populate_record(NULL::%s,
    merge_health_metrics(to_jsonb(current_row), %s)) AS merged)`, assignments, assignments, table, candidate)
	}
	patch := "$3::jsonb"
	if table == "health_sleep" {
		// Compare partial sleep timestamps using the same precision and
		// offset representation as the stored timestamptz columns.
		patch = "to_jsonb(jsonb_populate_record(NULL::health_sleep, $3::jsonb))"
	}
	// The second column names the submitted fields whose stored value differs.
	returning := func(candidate string) string {
		return fmt.Sprintf(` RETURNING (to_jsonb(current_row) - 'metric_meta') || jsonb_build_object('extra_data',current_row.extra_data::text),
    (SELECT array_agg(k ORDER BY k) FROM jsonb_each(%s) AS offered(k,v)
      WHERE v <> 'null' AND k NOT IN ('source_type','metric_meta','title','time_of_day','created_at')
        AND v IS DISTINCT FROM to_jsonb(current_row)->k)`, candidate)
	}
	list := strings.Join(fields, ", ")
	return healthStatement{
		// The empty branch of the UNION gives the parameters the types of the
		// columns. A new row passes the same rule with an empty stored record.
		upsert: fmt.Sprintf(`WITH input AS (SELECT %[2]s FROM %[1]s WHERE false UNION ALL SELECT %[3]s)
 INSERT INTO %[1]s AS current_row (%[2]s)
 SELECT %[2]s FROM jsonb_populate_record(NULL::%[1]s,
    (SELECT merge_health_metrics('{}', to_jsonb(input)) FROM input))
 ON CONFLICT (user_id,%[4]s) DO UPDATE SET %[5]s`, table, list, strings.Join(args, ", "), fields[1], merge("to_jsonb(EXCLUDED)")) + returning("(SELECT to_jsonb(input) FROM input)"),
		partial: fmt.Sprintf("UPDATE %s AS current_row SET %s WHERE user_id=$1 AND %s=$2", table, merge(patch), fields[1]) + returning(patch),
	}
}

// writeHealth runs a merge statement. An entry by a person receives the stored
// row, so the caller can show the values that count.
func writeHealth(ctx context.Context, q healthWriter, query, source string, origin *model.HealthOrigin, record any, args ...any) error {
	var raw []byte
	var notStored []string
	err := q.QueryRow(ctx, query, args...).Scan(&raw, &notStored)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "P4001" {
		return ErrHealthConflict
	}
	if err != nil {
		return err
	}
	if origin != nil {
		origin.NotStored = notStored
	}
	if source == "manual" || source == "manual_override" {
		return json.Unmarshal(raw, record)
	}
	return nil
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
	patch["metric_meta"] = healthMetadata(s.SourceType, s.CalendarDate, &s.Origin)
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
	return writeHealth(ctx, tx, sleepStatement.partial, s.SourceType, &s.Origin, s, s.UserID, s.CalendarDate, patch)
}

func prepareSleep(ctx context.Context, tx pgx.Tx, s *model.HealthSleep) (bool, error) {
	if s.SleepStartUTC == nil || s.SleepEndUTC == nil {
		// A partial assessment can supplement a known night, never redefine
		// its endpoints or manufacture a window at midnight.
		err := writePartialSleep(ctx, tx, s)
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrIncompleteSleep
		}
		return false, err
	}
	if !s.SleepEndUTC.After(*s.SleepStartUTC) {
		return false, ErrIncompleteSleep
	}
	if s.SourceType != "garmin_fit" && s.SourceType != "garmin" {
		return true, nil
	}
	// Displace a chain of legacy start-day entries from newest to oldest.
	// Their files may arrive later or never. Keep the entire row and use the
	// account zone until the matching FIT supplies its actual wake date.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "sleep:"+s.UserID); err != nil {
		return false, err
	}
	type move struct{ from, to string }
	var moves []move
	day := s.CalendarDate
	for {
		var wake, source string
		var later, earlier, legacy, placeholder bool
		err := tx.QueryRow(ctx, `SELECT to_char(sleep_end_utc AT TIME ZONE COALESCE(NULLIF(u.timezone,''),'UTC'),'YYYY-MM-DD'),
 h.source_type,sleep_start_utc >= $3, sleep_end_utc <= $4, metric_meta IS NULL,
 COALESCE(metric_meta->'sleep_start_utc' ? 'placeholder' OR metric_meta->'sleep_end_utc' ? 'placeholder', false)
 OR (h.source_type='mobile' AND sleep_start_utc=sleep_end_utc)
 FROM health_sleep h JOIN users u ON u.id=h.user_id
 WHERE h.user_id=$1 AND h.calendar_date=$2 FOR UPDATE OF h`, s.UserID, day, s.SleepEndUTC, s.SleepStartUTC).Scan(&wake, &source, &later, &earlier, &legacy, &placeholder)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return false, err
		}
		if day == s.CalendarDate && placeholder {
			break
		}
		if day == s.CalendarDate && earlier {
			return false, ErrHealthConflict
		}
		if day == s.CalendarDate && !later {
			break
		}
		if source != "garmin_fit" || !legacy || wake <= day {
			return false, ErrHealthConflict
		}
		moves = append(moves, move{day, wake})
		day = wake
	}
	for _, m := range slices.Backward(moves) {
		if _, err := tx.Exec(ctx, `UPDATE health_sleep SET calendar_date=$3 WHERE user_id=$1 AND calendar_date=$2`, s.UserID, m.from, m.to); err != nil {
			return false, err
		}
	}
	if s.SourceType == "garmin_fit" {
		if err := moveHealthRecord(ctx, tx, sleepStatement, "health_sleep", "calendar_date",
			"source_type='garmin_fit' AND sleep_start_utc=$3 AND sleep_end_utc=$4",
			s.UserID, s.CalendarDate, s.SleepStartUTC, s.SleepEndUTC); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Reconcile only an identified import or a matching legacy device value.
// Manual rows and independently recorded measurements are never candidates.
func reconcileMeasurement(ctx context.Context, tx pgx.Tx, table, match, uid, key string, at, legacy time.Time, values ...any) error {
	if key == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, uid+":"+table+":"+key); err != nil {
		return err
	}
	statement := weightEntryStatement
	if table == "health_blood_pressure" {
		statement = bloodPressureStatement
	}
	return moveHealthRecord(ctx, tx, statement, table, "measured_at_utc",
		"source_type='garmin' AND (metric_meta->>'key'=$3 OR (metric_meta IS NULL AND measured_at_utc=$4 AND "+match+"))",
		append([]any{uid, at, key, legacy}, values...)...)
}

// The table, key column and predicate come exclusively from the fixed
// statements above. Preserve complementary fields even when a previous
// partial replay already created the destination. The caller owns the lock.
func moveHealthRecord(ctx context.Context, tx pgx.Tx, statement healthStatement, table, column, match string, args ...any) error {
	where := " WHERE user_id=$1 AND " + column + "<>$2 AND " + match
	target := "SELECT 1 FROM " + table + " WHERE user_id=$1 AND " + column + "=$2"
	_, err := tx.Exec(ctx, "UPDATE "+table+" SET "+column+"=$2"+where+" AND NOT EXISTS("+target+")", args...)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		return ErrHealthConflict
	}
	if err != nil {
		return err
	}
	// An already occupied key can contain a newer reading. Only supplement
	// missing fields. Any conflict rolls the deletion back with the upsert.
	rows, err := tx.Query(ctx, "DELETE FROM "+table+" AS prior"+where+` RETURNING to_jsonb(prior) ||
        CASE WHEN metric_meta IS NULL THEN '{"metric_meta":{"all":{"legacy":true}}}'::jsonb ELSE '{}' END`, args...)
	if err != nil {
		return err
	}
	previous, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	if len(previous) == 0 {
		return nil
	}
	var owner string
	if err := tx.QueryRow(ctx, "SELECT source_type FROM "+table+" WHERE user_id=$1 AND "+column+"=$2 FOR UPDATE", args[0], args[1]).Scan(&owner); err != nil {
		return err
	}
	if owner == "manual" || owner == "manual_override" {
		return ErrHealthConflict
	}
	for _, raw := range previous {
		var patch []byte
		err = tx.QueryRow(ctx, `SELECT jsonb_object_agg(k,v) FROM `+table+` dest
            CROSS JOIN jsonb_each($3::jsonb) AS item(k,v)
            WHERE dest.user_id=$1 AND dest.`+column+`=$2
              AND (k IN ('source_type','metric_meta') OR to_jsonb(dest)->>k IS NULL)`, args[0], args[1], raw).Scan(&patch)
		if err != nil {
			return err
		}
		if err := writeHealth(ctx, tx, statement.partial, "garmin", nil, nil, args[0], args[1], patch); err != nil {
			return err
		}
	}
	return nil
}
