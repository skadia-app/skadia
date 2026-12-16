package database

import (
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// buildFilterSQL constructs dynamic WHERE conditions from ActivityFilters.
// startIdx counts the existing arguments. The first is always the user ID.
// Returns the SQL fragment (e.g. "AND (sport_type = ANY($2)) AND (...)") and args slice.
func buildFilterSQL(filters model.ActivityFilters, startIdx int) (string, []any) {
	var conds []string
	var args []any
	idx := startIdx

	if len(filters.SportPredicates) > 0 {
		var parts []string
		for _, pred := range filters.SportPredicates {
			idx++
			sportIdx := idx
			args = append(args, pred.Sport)
			if pred.SubType == nil {
				parts = append(parts, fmt.Sprintf("sport_type = $%d", sportIdx))
				continue
			}
			idx++
			subIdx := idx
			args = append(args, *pred.SubType)
			parts = append(parts, fmt.Sprintf("(sport_type = $%d AND COALESCE(sub_type, '') = $%d)", sportIdx, subIdx))
		}
		if len(parts) > 0 {
			conds = append(conds, "("+strings.Join(parts, " OR ")+")")
		}
	} else if len(filters.SportTypes) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("sport_type = ANY($%d)", idx))
		args = append(args, filters.SportTypes)
	}
	if len(filters.SubTypes) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("sub_type = ANY($%d)", idx))
		args = append(args, filters.SubTypes)
	}
	// NOTE: (started_at AT TIME ZONE COALESCE(timezone, 'UTC'))::date cannot use
	// the (user_id, started_at) index because it's a non-deterministic expression
	// over two columns. This is acceptable for per-user queries (filtered by user_id
	// first). If performance becomes an issue with 10k+ activities, consider a
	// stored generated local_date column.
	if filters.DateFrom != "" {
		idx++
		conds = append(conds, fmt.Sprintf("(started_at AT TIME ZONE COALESCE(timezone, 'UTC'))::date >= $%d::date", idx))
		args = append(args, filters.DateFrom)
	}
	if filters.DateTo != "" {
		idx++
		conds = append(conds, fmt.Sprintf("(started_at AT TIME ZONE COALESCE(timezone, 'UTC'))::date <= $%d::date", idx))
		args = append(args, filters.DateTo)
	}
	if filters.IsIndoor != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_indoor = $%d", idx))
		args = append(args, *filters.IsIndoor)
	}
	if filters.IsElectric != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_electric = $%d", idx))
		args = append(args, *filters.IsElectric)
	}
	if filters.IsVirtual != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_virtual = $%d", idx))
		args = append(args, *filters.IsVirtual)
	}
	if filters.IsCommute != nil {
		idx++
		conds = append(conds, fmt.Sprintf("is_commute = $%d", idx))
		args = append(args, *filters.IsCommute)
	}
	if filters.HasGPS != nil {
		idx++
		conds = append(conds, fmt.Sprintf("has_gps = $%d", idx))
		args = append(args, *filters.HasGPS)
	}
	if filters.HasLocation != nil {
		if *filters.HasLocation {
			conds = append(conds, "location_lat IS NOT NULL AND location_lng IS NOT NULL")
		} else {
			conds = append(conds, "(location_lat IS NULL OR location_lng IS NULL)")
		}
	}
	if len(filters.CountryCodes) > 0 {
		if codes := normalizeCountryCodes(filters.CountryCodes); len(codes) > 0 {
			idx++
			conds = append(conds, fmt.Sprintf("visited_country_codes && $%d::text[]", idx))
			args = append(args, codes)
		}
	}
	if filters.GearID != "" {
		idx++
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM activity_gear_assignments aga"+
				" WHERE aga.activity_id = activities.id AND aga.gear_id = $%d::uuid AND aga.role_key = 'primary')",
			idx))
		args = append(args, filters.GearID)
	}
	if filters.Search != "" {
		idx++
		// The EXISTS subquery is self-contained (uses activities.id, not the outer rgm alias)
		// so it works in both the main list query and the COUNT query.
		conds = append(conds, fmt.Sprintf(`(
			title ILIKE '%%' || $%d || '%%'
			OR title_auto ILIKE '%%' || $%d || '%%'
			OR EXISTS (
				SELECT 1 FROM recording_group_members rgm_p
				JOIN recording_group_members rgm_s ON rgm_s.group_id = rgm_p.group_id
				JOIN activities a_s ON a_s.id = rgm_s.activity_id
				WHERE rgm_p.activity_id = activities.id
				  AND rgm_s.activity_id != activities.id
				  AND (a_s.title ILIKE '%%' || $%d || '%%' OR a_s.title_auto ILIKE '%%' || $%d || '%%')
			)
		)`, idx, idx, idx, idx))
		args = append(args, filters.Search)
	}
	if filters.LiftReview == "pending" {
		conds = append(conds, `EXISTS (
			SELECT 1
			FROM activity_lift_candidates alc
			WHERE alc.activity_id = activities.id
			  AND NOT alc.confirmed
			  AND NOT alc.rejected_by_user
		)`)
	}
	if filters.ValueReview == "open" {
		conds = append(conds, valueReviewOpenSQL("$1"))
	}
	if len(filters.IncludeTags) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("id IN (SELECT activity_id FROM activity_tags WHERE tag_id = ANY($%d))", idx))
		args = append(args, filters.IncludeTags)
	}
	if len(filters.ExcludeTags) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf("id NOT IN (SELECT activity_id FROM activity_tags WHERE tag_id = ANY($%d))", idx))
		args = append(args, filters.ExcludeTags)
	}
	if len(filters.IncludeGear) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM activity_gear_assignments aga"+
				" WHERE aga.activity_id = activities.id AND aga.gear_id = ANY($%d::uuid[]) AND aga.role_key = 'primary')",
			idx))
		args = append(args, filters.IncludeGear)
	}
	if len(filters.ExcludeGear) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"NOT EXISTS (SELECT 1 FROM activity_gear_assignments aga"+
				" WHERE aga.activity_id = activities.id AND aga.gear_id = ANY($%d::uuid[]) AND aga.role_key = 'primary')",
			idx))
		args = append(args, filters.ExcludeGear)
	}
	if len(filters.IncludeDevices) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"(recording_device_id = ANY($%d) OR id IN ("+
				"SELECT activity_id FROM activity_sensors WHERE device_id = ANY($%d) "+
				"UNION "+
				"SELECT activity_id FROM activity_developer_apps WHERE device_id = ANY($%d)))",
			idx, idx, idx))
		args = append(args, filters.IncludeDevices)
	}
	if len(filters.ExcludeDevices) > 0 {
		idx++
		conds = append(conds, fmt.Sprintf(
			"(recording_device_id IS NULL OR recording_device_id != ALL($%d)) "+
				"AND id NOT IN ("+
				"SELECT activity_id FROM activity_sensors WHERE device_id = ANY($%d) "+
				"UNION "+
				"SELECT activity_id FROM activity_developer_apps WHERE device_id = ANY($%d))",
			idx, idx, idx))
		args = append(args, filters.ExcludeDevices)
	}

	if len(conds) == 0 {
		return "", nil
	}
	// The fragment is spliced after the caller's user_id and visibility
	// predicates. Wrap every condition so a top-level OR inside one of them
	// can never escape that scope through operator precedence.
	return "AND (" + strings.Join(conds, ") AND (") + ")", args
}
