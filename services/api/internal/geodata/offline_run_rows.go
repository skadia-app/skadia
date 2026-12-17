package geodata

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// offlineState is the row of geo_offline_state as a run reads it.
type offlineState struct {
	TargetBuild, TargetSchema  *string
	MoveSince, MoveRequestedAt *time.Time
	LatestBuild                *string
	LatestCheckedAt            *time.Time
	BytesPerSecond             *float64
	// LegacyReplaceConfirmedAt is set once an admin confirmed that the
	// managed map replaces the legacy archive.
	LegacyReplaceConfirmedAt *time.Time
	Now                      time.Time // database time of the read
}

func loadOfflineState(ctx context.Context, q Querier) (offlineState, error) {
	var s offlineState
	err := q.QueryRow(ctx, `
		SELECT target_build, target_schema, move_since, move_requested_at, latest_build, latest_checked_at,
		       bytes_per_second, legacy_replace_confirmed_at, clock_timestamp()
		  FROM geo_offline_state`).Scan(&s.TargetBuild, &s.TargetSchema, &s.MoveSince, &s.MoveRequestedAt,
		&s.LatestBuild, &s.LatestCheckedAt, &s.BytesPerSecond, &s.LegacyReplaceConfirmedAt, &s.Now)
	if err != nil {
		return s, fmt.Errorf("read offline map state: %w", err)
	}
	return s, nil
}

// offlineCellRow is one row of geo_offline_cells.
type offlineCellRow struct {
	Cell         string
	Key          *string
	Build        *string
	Schema       *string
	Fingerprint  *string
	Inputs       []offlinemap.InputRef
	BuiltAt      *time.Time
	WorkingJobID *string
	Err          *ErrorInfo
	// ErrInputs are the inputs of the attempt that failed with Err; nil
	// when they are not known (the overview, a removal, a run that ended
	// without recording its cell: interrupted).
	ErrInputs     []offlinemap.InputRef
	NextAttemptAt *time.Time
	SizeBytes     *int64
}

// offlineCellError is geo_offline_cells.error: the failure and the inputs
// the failed attempt built the cell for, so that the failure is told only
// to the areas it concerns (errorFor).
type offlineCellError struct {
	ErrorInfo
	Inputs []offlinemap.InputRef `json:"inputs,omitempty"`
}

// errorFor reports whether the cell's error concerns the area with the
// cell input ref: the failed attempt built the cell with the area among its
// inputs, its inputs are not known, or the cell waits for an admin's
// decision (no run builds it for the area until then). A failure of an
// attempt made before the area touched the cell does not count: the area's
// own first attempt decides (offline map runs retry the cell for it).
func (r *offlineCellRow) errorFor(ref offlinemap.InputRef) bool {
	if r == nil || r.Err == nil {
		return false
	}
	return r.ErrInputs == nil || slices.Contains(r.ErrInputs, ref) || waitsForDecision(r.Err)
}

const offlineCellsSelect = `
		SELECT cell, key, build, schema_version, fingerprint, inputs, built_at, working_job_id::text, error,
		       next_attempt_at, size_bytes
		  FROM geo_offline_cells`

// loadOfflineCells returns every row of geo_offline_cells by cell name.
func loadOfflineCells(ctx context.Context, q Querier) (map[string]*offlineCellRow, error) {
	return queryOfflineCells(ctx, q, offlineCellsSelect)
}

// loadOfflineCellsNamed returns the rows of geo_offline_cells among names
// (cell names or offlinemap.OverviewID) by cell name; a name without a row
// is missing from the result.
func loadOfflineCellsNamed(ctx context.Context, q Querier, names []string) (map[string]*offlineCellRow, error) {
	return queryOfflineCells(ctx, q, offlineCellsSelect+` WHERE cell = ANY($1::text[])`, names)
}

func queryOfflineCells(ctx context.Context, q Querier, sql string, args ...any) (map[string]*offlineCellRow, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read offline map cells: %w", err)
	}
	defer rows.Close()
	out := map[string]*offlineCellRow{}
	for rows.Next() {
		var (
			r              offlineCellRow
			inputs, errRaw []byte
		)
		if err := rows.Scan(&r.Cell, &r.Key, &r.Build, &r.Schema, &r.Fingerprint, &inputs, &r.BuiltAt,
			&r.WorkingJobID, &errRaw, &r.NextAttemptAt, &r.SizeBytes); err != nil {
			return nil, fmt.Errorf("scan offline map cell: %w", err)
		}
		if err := json.Unmarshal(inputs, &r.Inputs); err != nil {
			return nil, fmt.Errorf("offline map cell %s: inputs: %w", r.Cell, err)
		}
		if len(errRaw) > 0 && string(errRaw) != "null" {
			var info offlineCellError
			if err := json.Unmarshal(errRaw, &info); err != nil {
				return nil, fmt.Errorf("offline map cell %s: error: %w", r.Cell, err)
			}
			r.Err, r.ErrInputs = &info.ErrorInfo, info.Inputs
		}
		out[r.Cell] = &r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read offline map cells: %w", err)
	}
	return out, nil
}

// schemaMajorOf returns the major of a stored schema version; ok is false
// for a missing or unreadable one.
func schemaMajorOf(raw *string) (int, bool) {
	if raw == nil {
		return 0, false
	}
	meta, err := json.Marshal(map[string]string{"version": *raw})
	if err != nil {
		return 0, false
	}
	v, err := offlinemap.ParseSchemaVersion(meta)
	if err != nil {
		return 0, false
	}
	return v.Major, true
}

// onSchemaMajor reports whether a stored schema version is of
// offlinemap.SchemaMajor.
func onSchemaMajor(raw *string) bool {
	m, ok := schemaMajorOf(raw)
	return ok && m == offlinemap.SchemaMajor
}

// waitsForDecision reports whether a cell's error keeps it from automatic
// runs until an admin acts ("Erneut versuchen" or a new request).
func waitsForDecision(info *ErrorInfo) bool {
	return info != nil && (info.Code == CodeTimeout || info.Code == CodeDiskLow || info.Code == CodeInterrupted)
}

// retriesAfterDelay reports whether a failure code retries after
// offlineRetryDelay (next_attempt_at); the other codes are retried by the
// next run or wait for a decision.
func retriesAfterDelay(code string) bool {
	switch code {
	case CodeUpstreamUnavailable, CodeVerifyFailed, CodeStoreFailed, CodeCancelled:
		return true
	}
	return false
}
