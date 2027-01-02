package database

import (
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// The conditions on what a user did, as the statistics and the assistant both
// offer them. Each method decides whether the condition selects units or whole
// outings. A nil or empty argument selects everything.

// Sports keeps the units of one of the sports. A sport without a sub type
// includes all of them, an empty sub type stands for activities without one. The
// sport multisport stands for all units of multisport activities.
func (f *OutingFilter) Sports(sports []sport.Predicate) {
	var conditions []string
	for _, wanted := range sports {
		switch {
		case wanted.Sport == "multisport" && (wanted.SubType == nil || *wanted.SubType == ""):
			// Every leg, and a multisport activity entered without legs. The sport has
			// no sub types, so asking for none of them is no restriction.
			conditions = append(conditions, `(a.sport_type = 'multisport' OR whole.id IS NOT NULL)`)
		case wanted.SubType != nil:
			conditions = append(conditions, "(a.sport_type = "+f.Arg(wanted.Sport)+" AND COALESCE(a.sub_type, '') = "+f.Arg(*wanted.SubType)+")")
		default:
			conditions = append(conditions, "a.sport_type = "+f.Arg(wanted.Sport))
		}
	}
	if len(conditions) > 0 {
		f.transitions = !slices.ContainsFunc(sports, func(wanted sport.Predicate) bool { return wanted.Sport != transitionSport })
		f.Units(strings.Join(conditions, " OR "))
	}
}

// SportTypes is Sports for sports without a sub type.
func (f *OutingFilter) SportTypes(sportTypes []string) {
	var sports []sport.Predicate
	for _, sportType := range sportTypes {
		sports = append(sports, sport.Predicate{Sport: sportType})
	}
	f.Sports(sports)
}

// SubTypes keeps the units with one of the sub types, of whatever sport.
func (f *OutingFilter) SubTypes(subTypes []string) {
	if len(subTypes) > 0 {
		f.Units("a.sub_type = ANY(" + f.Arg(subTypes) + ")")
	}
}

// Gear keeps the units done with one of the gear items (UnitGearSQL).
func (f *OutingFilter) Gear(items []uuid.UUID) {
	if len(items) > 0 {
		f.Units(UnitGearSQL("a.id", "whole.id") + " = ANY(" + f.Arg(items) + "::uuid[])")
	}
}

// WithoutGear keeps the units done with none of the gear items.
func (f *OutingFilter) WithoutGear(items []uuid.UUID) {
	if len(items) > 0 {
		f.Units("(" + UnitGearSQL("a.id", "whole.id") + " = ANY(" + f.Arg(items) + "::uuid[])) IS NOT TRUE")
	}
}

// Modifiers keeps the units that are, or are not, electric, indoor and virtual.
func (f *OutingFilter) Modifiers(electric, indoor, virtual *bool) {
	for _, flag := range []struct {
		column string
		want   *bool
	}{{"is_electric", electric}, {"is_indoor", indoor}, {"is_virtual", virtual}} {
		if flag.want != nil {
			f.Units("a." + flag.column + " = " + f.Arg(*flag.want))
		}
	}
}

// AnyTag keeps the outings that have one of the tags at any of their recordings.
func (f *OutingFilter) AnyTag(tags []uuid.UUID) {
	if len(tags) > 0 {
		f.Any(f.taggedSQL(tags))
	}
}

// NoTag keeps the outings that have none of the tags at any of their recordings.
func (f *OutingFilter) NoTag(tags []uuid.UUID) {
	if len(tags) > 0 {
		f.None(f.taggedSQL(tags))
	}
}

func (f *OutingFilter) taggedSQL(tags []uuid.UUID) string {
	return "a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = ANY(" + f.Arg(tags) + "::uuid[]))"
}

// Commute keeps the outings that are a commute at any of their recordings, or at
// none. The flag sets the system tag, but not the other way round, and an account
// can lack the tag.
func (f *OutingFilter) Commute(want *bool) {
	f.anyOrNone(commuteSQL(), want)
}

func commuteSQL() string { return "a.is_commute OR " + systemTagSQL("is_commute") }

// CommuteSQL is OutingFilter.Commute for a query that selects single recordings:
// the condition that activity a belongs to an outing that is a commute, or to one
// that is not. So the legs of an outing and its other devices are found together.
// The sources of a fusion have no outing of their own and go by themselves. $1 is
// the id of the user.
func CommuteSQL(want bool) string {
	recordings := "(" + recordingsOfOutingsSQL("$1") + ")"
	commutes := `(` + commuteSQL() + ` OR a.id IN (SELECT of_outing.activity_id FROM ` + recordings + ` of_outing
		WHERE (of_outing.outing_id IN (` + outingsOfRecordingsSQL(recordings, "$1", commuteSQL()) + `)) IS TRUE)) IS TRUE`
	if want {
		return commutes
	}
	return "NOT (" + commutes + ")"
}

// Race keeps the outings with the system tag for a race at any of their
// recordings, or at none.
func (f *OutingFilter) Race(want *bool) { f.anyOrNone(systemTagSQL("race"), want) }

// systemTagSQL is the condition that an activity a has the system tag with the
// code.
func systemTagSQL(code string) string {
	return "a.id IN (SELECT at.activity_id FROM activity_tags at JOIN tags t ON t.id = at.tag_id" +
		" WHERE t.system_code = '" + code + "' AND t.user_id = $1 AND t.is_system)"
}

func (f *OutingFilter) anyOrNone(condition string, want *bool) {
	switch {
	case want == nil:
	case *want:
		f.Any(condition)
	default:
		f.None(condition)
	}
}

// Countries keeps the outings that visited one of the countries (ISO 3166-1
// alpha-2, upper case).
func (f *OutingFilter) Countries(codes []string) {
	if len(codes) > 0 {
		f.Any("a.visited_country_codes && " + f.Arg(codes) + "::text[]")
	}
}

// DistanceBetween limits what the selected units of an outing add up to, in
// kilometres.
func (f *OutingFilter) DistanceBetween(minKM, maxKM *float64) {
	if minKM != nil {
		f.Totals("outing.distance_m >= " + f.Arg(*minKM*1000))
	}
	if maxKM != nil {
		f.Totals("outing.distance_m <= " + f.Arg(*maxKM*1000))
	}
}
