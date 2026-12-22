package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrHealthConflict = errors.New("existing health metric requires explicit override")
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
