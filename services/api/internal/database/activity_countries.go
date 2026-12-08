package database

import (
	"context"
	"slices"
	"strings"
)

// normalizeCountryCode returns raw as an upper-case two-letter code, or ""
// when it is not two ASCII letters.
func normalizeCountryCode(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		return ""
	}
	return code
}

func normalizeCountryCodes(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		code := normalizeCountryCode(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	slices.Sort(out)
	return out
}

// countryCodeFromRegion returns the code of a region that is a country (or
// stands for one) itself; regions mapped through a country ancestor give "".
func countryCodeFromRegion(region string) string {
	region = strings.ToLower(strings.TrimSpace(region))
	if iso, ok := regionToISO[region]; ok && !regionISOFromAncestor[region] {
		return iso
	}
	return ""
}

// RefreshActivityVisitedCountries recomputes visited_country_codes from the
// start, end and manual-location country codes plus every country boundary
// the activity's track intersects. Activities without codes or track keep an
// empty list.
func (db *DB) RefreshActivityVisitedCountries(ctx context.Context, activityID string) error {
	_, err := withOSMBoundaryColumns(ctx, db, func(cols osmBoundaryColumns) (struct{}, error) {
		return struct{}{}, refreshActivityVisitedCountries(ctx, db.Pool, cols, activityID)
	})
	return err
}

func refreshActivityVisitedCountries(ctx context.Context, q countryQuerier, cols osmBoundaryColumns, activityID string) error {
	var pointCodes []string
	if err := q.QueryRow(ctx, `
		SELECT COALESCE(array_agg(code ORDER BY code), '{}')::text[]
		FROM (
			SELECT DISTINCT upper(trim(code)) AS code
			FROM activities a,
			     unnest(ARRAY[a.start_country_code, a.end_country_code, a.location_country_code]) AS code
			WHERE a.id = $1
			  AND code IS NOT NULL
			  AND length(trim(code)) = 2
		) c
	`, activityID).Scan(&pointCodes); err != nil {
		return err
	}

	// Countries crossed by the track, so border-crossing activities list
	// every country even when only the start or end point has a code.
	trackCodes, err := trackCountryCodes(ctx, q, cols, activityID)
	if err != nil {
		return err
	}
	codes := normalizeCountryCodes(append(pointCodes, trackCodes...))

	_, err = q.Exec(ctx, `
		UPDATE activities
		SET visited_country_codes = $2
		WHERE id = $1
	`, activityID, codes)
	return err
}

func (db *DB) UpdateActivityLocationCountryFields(ctx context.Context, activityID, country, countryCode string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			location_country      = NULLIF($2, ''),
			location_country_code = NULLIF($3, '')
		WHERE id = $1`,
		activityID, country, countryCode,
	)
	return err
}
