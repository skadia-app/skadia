package database

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ActivityCountryBackfillCandidate identifies one activity for the country
// backfill.
type ActivityCountryBackfillCandidate struct {
	ID     string
	UserID string
}

// activityCountryBackfillPredicate selects activities whose point country
// codes or visited countries may still be derivable from local boundary data:
// a start/end point (non-virtual) or manual location without a valid code,
// or an empty visited-country list. force selects every activity with a
// point or a track.
const activityCountryBackfillPredicate = `(
	(NOT a.is_virtual AND a.start_location IS NOT NULL AND NULLIF(trim(a.start_country_code), '') IS NULL)
	OR (NOT a.is_virtual AND a.end_location IS NOT NULL AND NULLIF(trim(a.end_country_code), '') IS NULL)
	OR (a.location_lat IS NOT NULL AND a.location_lng IS NOT NULL AND NULLIF(trim(a.location_country_code), '') IS NULL)
	OR (
		cardinality(a.visited_country_codes) = 0
		AND (
			(NOT a.is_virtual AND (a.start_location IS NOT NULL OR a.end_location IS NOT NULL))
			OR (a.location_lat IS NOT NULL AND a.location_lng IS NOT NULL)
			OR NULLIF(trim(a.start_country_code), '') IS NOT NULL
			OR NULLIF(trim(a.end_country_code), '') IS NOT NULL
			OR NULLIF(trim(a.location_country_code), '') IS NOT NULL
		)
	)
)`

const activityCountryBackfillForcePredicate = `(
	(NOT a.is_virtual AND (a.start_location IS NOT NULL OR a.end_location IS NOT NULL))
	OR (a.location_lat IS NOT NULL AND a.location_lng IS NOT NULL)
	OR EXISTS (SELECT 1 FROM activity_tracks t WHERE t.activity_id = a.id)
)`

func activityCountryBackfillWhere(force bool) string {
	if force {
		return activityCountryBackfillForcePredicate
	}
	return activityCountryBackfillPredicate
}

// CountActivityCountryBackfillCandidates counts the activities the country
// backfill would process.
func (db *DB) CountActivityCountryBackfillCandidates(ctx context.Context, force bool) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM activities a WHERE `+activityCountryBackfillWhere(force),
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count activity country backfill candidates: %w", err)
	}
	return n, nil
}

// ListActivityCountryBackfillCandidates returns up to limit candidates with
// an ID greater than afterID, ordered by ID, for keyset pagination. Pass ""
// to start from the beginning.
func (db *DB) ListActivityCountryBackfillCandidates(ctx context.Context, afterID string, limit int, force bool) ([]ActivityCountryBackfillCandidate, error) {
	return listActivityCountryBackfillCandidates(ctx, db.Pool, afterID, limit, force)
}

func listActivityCountryBackfillCandidates(ctx context.Context, q countryQuerier, afterID string, limit int, force bool) ([]ActivityCountryBackfillCandidate, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, a.user_id::text
		FROM activities a
		WHERE ($1::uuid IS NULL OR a.id > $1)
		  AND `+activityCountryBackfillWhere(force)+`
		ORDER BY a.id
		LIMIT $2`,
		nullIfEmpty(afterID), limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list activity country backfill candidates: %w", err)
	}
	defer rows.Close()
	var out []ActivityCountryBackfillCandidate
	for rows.Next() {
		var c ActivityCountryBackfillCandidate
		if err := rows.Scan(&c.ID, &c.UserID); err != nil {
			return nil, fmt.Errorf("scan activity country backfill candidate: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activity country backfill candidates: %w", err)
	}
	return out, nil
}

// resolveBackfillCountry decides the country name and code to store for a
// point whose code is missing, using only local boundary data. Name and code
// stay a pair from one source: an existing name only receives the local code
// when it names the same country.
func resolveBackfillCountry(existingName *string, local *CountryBoundary) (name, code string, ok bool) {
	if local == nil {
		return "", "", false
	}
	existing := ""
	if existingName != nil {
		existing = strings.TrimSpace(*existingName)
	}
	if existing == "" {
		if strings.TrimSpace(local.Name) == "" {
			return "", "", false
		}
		return local.Name, local.Code, true
	}
	if local.Code == "" {
		return "", "", false
	}
	if CountryNameMatchesCode(existing, local.Code) || SameCountryName(existing, local.Name) {
		return *existingName, local.Code, true
	}
	return "", "", false
}

// countryPoint is one geocodable point of an activity.
type countryPoint struct {
	nameCol, codeCol string
	lat, lng         *float64
	name, code       *string
}

// BackfillActivityCountries fills missing country names and ISO codes of the
// activity's start, end and manual-location points from local boundary data
// (no external geocoding) and recomputes its visited countries. It touches
// only the given user's activity and reports whether any point changed.
func (db *DB) BackfillActivityCountries(ctx context.Context, userID, activityID string) (bool, error) {
	return withOSMBoundaryColumns(ctx, db, func(cols osmBoundaryColumns) (bool, error) {
		return backfillActivityCountries(ctx, db.Pool, cols, userID, activityID)
	})
}

func backfillActivityCountries(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, userID, activityID string) (bool, error) {
	var (
		isVirtual bool
		start     = countryPoint{nameCol: "start_country", codeCol: "start_country_code"}
		end       = countryPoint{nameCol: "end_country", codeCol: "end_country_code"}
		location  = countryPoint{nameCol: "location_country", codeCol: "location_country_code"}
	)
	err := q.QueryRow(ctx, `
		SELECT is_virtual,
		       ST_Y(start_location), ST_X(start_location), start_country, start_country_code,
		       ST_Y(end_location), ST_X(end_location), end_country, end_country_code,
		       location_lat, location_lng, location_country, location_country_code
		FROM activities
		WHERE id = $1 AND user_id = $2`,
		activityID, userID,
	).Scan(&isVirtual,
		&start.lat, &start.lng, &start.name, &start.code,
		&end.lat, &end.lng, &end.name, &end.code,
		&location.lat, &location.lng, &location.name, &location.code,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load activity countries: %w", err)
	}

	points := []countryPoint{location}
	if !isVirtual {
		points = append(points, start, end)
	}

	args := []any{activityID, userID}
	var sets, guards []string
	for _, p := range points {
		if p.lat == nil || p.lng == nil || (p.code != nil && normalizeCountryCode(*p.code) != "") {
			continue
		}
		local, err := countryAtPoint(ctx, q, cols, *p.lat, *p.lng)
		if err != nil {
			return false, err
		}
		name, code, ok := resolveBackfillCountry(p.name, local)
		if !ok {
			continue
		}
		// Optimistic guard: write only if the point is still unresolved and
		// its name unchanged since it was read, so a concurrent enrichment
		// result is never overwritten or mixed with this one.
		guard := fmt.Sprintf("NULLIF(trim(%s), '') IS NULL AND %s IS NOT DISTINCT FROM $%d",
			p.codeCol, p.nameCol, len(args)+1)
		guards = append(guards, "("+guard+")")
		args = append(args, p.name, name, nullIfEmpty(code))
		nameArg, codeArg := "$"+strconv.Itoa(len(args)-1), "$"+strconv.Itoa(len(args))
		sets = append(sets,
			fmt.Sprintf("%s = CASE WHEN %s THEN %s ELSE %s END", p.nameCol, guard, nameArg, p.nameCol),
			fmt.Sprintf("%s = CASE WHEN %s THEN %s ELSE %s END", p.codeCol, guard, codeArg, p.codeCol),
		)
	}

	changed := false
	if len(sets) > 0 {
		tag, err := q.Exec(ctx,
			`UPDATE activities SET `+strings.Join(sets, ", ")+`
			 WHERE id = $1 AND user_id = $2 AND (`+strings.Join(guards, " OR ")+`)`,
			args...,
		)
		if err != nil {
			return false, fmt.Errorf("update activity countries: %w", err)
		}
		changed = tag.RowsAffected() > 0
	}

	if err := refreshActivityVisitedCountries(ctx, q, cols, activityID); err != nil {
		return changed, fmt.Errorf("refresh visited countries: %w", err)
	}
	return changed, nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
