package database

import (
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// activityListFilter returns the filters of the activity list. Sports, gear and
// the properties electric, indoor and virtual have to fit one and the same unit,
// such as a leg of a multisport activity, and a tag may be at any recording, as
// in the statistics. The other filters look at the listed activity alone.
func activityListFilter(filters model.ActivityFilters) OutingFilter {
	var f OutingFilter
	if len(filters.SportPredicates) > 0 {
		f.Sports(filters.SportPredicates)
	} else {
		f.SportTypes(filters.SportTypes)
	}
	f.SubTypes(filters.SubTypes)
	f.Modifiers(filters.IsElectric, filters.IsIndoor, filters.IsVirtual)
	if filters.GearID != nil {
		f.Gear([]uuid.UUID{*filters.GearID})
	}
	f.Gear(filters.IncludeGear)
	f.WithoutGear(filters.ExcludeGear)

	f.AnyTag(filters.IncludeTags)
	f.NoTag(filters.ExcludeTags)

	// The activity-local date uses both started_at and timezone, so the
	// (user_id, started_at) index can restrict the user but not the local date.
	if filters.DateFrom != "" {
		f.Whole(activityLocalDateSQL("a") + " >= " + f.Arg(filters.DateFrom) + "::date")
	}
	if filters.DateTo != "" {
		f.Whole(activityLocalDateSQL("a") + " <= " + f.Arg(filters.DateTo) + "::date")
	}
	if filters.IsCommute != nil {
		f.Whole("a.is_commute = " + f.Arg(*filters.IsCommute))
	}
	if filters.HasGPS != nil {
		f.Whole("a.has_gps = " + f.Arg(*filters.HasGPS))
	}
	if filters.HasLocation != nil {
		if *filters.HasLocation {
			f.Whole("a.location_lat IS NOT NULL AND a.location_lng IS NOT NULL")
		} else {
			f.Whole("a.location_lat IS NULL OR a.location_lng IS NULL")
		}
	}
	if codes := normalizeCountryCodes(filters.CountryCodes); len(codes) > 0 {
		f.Whole("a.visited_country_codes && " + f.Arg(codes) + "::text[]")
	}
	if filters.Search != "" {
		found := " ILIKE '%' || " + f.Arg(EscapeLike(filters.Search)) + " || '%'"
		f.Whole(`a.title` + found + ` OR a.title_auto` + found + ` OR EXISTS (
			SELECT 1 FROM recording_group_members rgm_p
			JOIN recording_group_members rgm_s ON rgm_s.group_id = rgm_p.group_id
			JOIN activities a_s ON a_s.id = rgm_s.activity_id
			WHERE rgm_p.activity_id = a.id
			  AND rgm_s.activity_id != a.id
			  AND (a_s.title` + found + ` OR a_s.title_auto` + found + `)
		)`)
	}
	if filters.LiftReview == "pending" {
		f.Whole(`EXISTS (
			SELECT 1
			FROM activity_lift_candidates alc
			WHERE alc.activity_id = a.id
			  AND NOT alc.confirmed
			  AND NOT alc.rejected_by_user
		)`)
	}
	if filters.ValueReview == "open" {
		f.Whole(valueReviewOpenSQL("$1"))
	}
	usedDevice := func(devices string) string {
		return "a.id IN (SELECT activity_id FROM activity_sensors WHERE device_id = ANY(" + devices + ")" +
			" UNION SELECT activity_id FROM activity_developer_apps WHERE device_id = ANY(" + devices + "))"
	}
	if len(filters.IncludeDevices) > 0 {
		devices := f.Arg(filters.IncludeDevices)
		f.Whole("a.recording_device_id = ANY(" + devices + ") OR " + usedDevice(devices))
	}
	if len(filters.ExcludeDevices) > 0 {
		devices := f.Arg(filters.ExcludeDevices)
		f.Whole("(a.recording_device_id IS NULL OR a.recording_device_id != ALL(" + devices + ")) AND NOT " + usedDevice(devices))
	}
	return f
}
