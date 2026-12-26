package database

import (
	"errors"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The array uses the same order for reading and writing the SQL projection.
// Keep exclusion flags at the storage boundary and expose positive choices.
type countingFlags [len(model.CountingAreas)]bool

func countingFlagsSQL(alias string) string {
	return "ARRAY[" + CountingColumnsSQL(alias) + "]"
}

func (flags countingFlags) counting() model.Counting {
	counts := make(model.Counting, len(flags))
	for i, excluded := range flags {
		counts[model.CountingAreas[i]] = !excluded
	}
	return counts
}

func (flags countingFlags) apply(a *model.Activity) {
	a.Counting = flags.counting()
	a.ExcludeFromStats = flags[CountingTotals]
	a.ExcludeFromHeatmap = flags[CountingHeatmap]
}

// Use the same parent and primary as the contribution views. A leg of a
// secondary recording can inherit from both. Never replace its own choices.
var inheritedCountingSQL = `CASE WHEN a.parent_id IS NOT NULL OR a.is_group_secondary THEN (
    SELECT jsonb_agg(jsonb_build_object(
        'id', src.id, 'flags', ` + countingFlagsSQL("src") + `,
        'virtual_parent', src.id = c.top_id AND src.is_virtual
    ) ORDER BY src.id = c.top_id DESC)
    FROM public.skadia_activity_contributions c
    JOIN public.activities src ON src.id IN (c.top_id, c.outing_id)
        AND src.user_id = c.user_id AND src.id <> c.activity_id
    WHERE c.activity_id = a.id AND c.user_id IS NOT DISTINCT FROM a.user_id
) END`

type countingSource struct {
	ID            string        `json:"id"`
	Flags         countingFlags `json:"flags"`
	VirtualParent bool          `json:"virtual_parent"`
}

func applyCountingSources(a *model.Activity, sources []countingSource) {
	for _, source := range sources {
		for i, excluded := range source.Flags {
			if !excluded || (source.VirtualParent && CountingArea(i) == CountingHeatmap) {
				continue
			}
			if a.CountingInherited == nil {
				a.CountingInherited = make(map[string][]string)
			}
			key := model.CountingAreas[i]
			a.CountingInherited[key] = append(a.CountingInherited[key], source.ID)
		}
	}
}

var ErrInvalidCounting = errors.New("invalid or conflicting activity counting settings")

// Support clients with the former switches until they have been replaced.
// Mixing both representations in one patch would make precedence ambiguous.
func setCountingColumns(b *setBuilder, update *model.ActivityUpdate, virtual bool) error {
	counts := update.Counting
	if update.ExcludeFromStats != nil || update.ExcludeFromHeatmap != nil {
		if counts != nil {
			return ErrInvalidCounting
		}
		counts = model.Counting{}
		if update.ExcludeFromStats != nil {
			for _, area := range model.LegacyStatsAreas {
				counts[area] = !*update.ExcludeFromStats
			}
		}
		if update.ExcludeFromHeatmap != nil {
			counts["heatmap"] = !*update.ExcludeFromHeatmap
		}
	}
	if virtual && counts["heatmap"] {
		return ErrVirtualHeatmapRequired
	}
	for area, count := range counts {
		column := model.CountingColumn(area)
		if column == "" {
			return ErrInvalidCounting
		}
		b.Set(column, !count)
	}
	return nil
}

// A new parent takes only the exclusions shared by all legs. The parent
// may already have its own heatmap exclusion because it is virtual.
var parentCountingSQL = buildParentCountingSQL()

func buildParentCountingSQL() string {
	var sets, aggregates []string
	for _, area := range model.CountingAreas {
		col := model.CountingColumn(area)
		sets = append(sets, col+" = parent."+col+" OR legs."+col)
		aggregates = append(aggregates, "bool_and("+col+") AS "+col)
	}
	return `UPDATE activities parent SET ` + strings.Join(sets, ", ") +
		` FROM (SELECT ` + strings.Join(aggregates, ", ") + `
		       FROM activities WHERE id = ANY($2::uuid[]) AND user_id = $3) legs
		  WHERE parent.id = $1 AND parent.user_id = $3
		  RETURNING ` + countingFlagsSQL("parent")
}

// When detaching, take over manual exclusions. A virtual parent's automatic
// heatmap exclusion already applies to each of its virtual legs.
var detachedCountingSQL = func() string {
	var sets []string
	for _, area := range model.CountingAreas {
		col := model.CountingColumn(area)
		inherited := "parent." + col
		if area == "heatmap" {
			inherited = "(" + inherited + " AND NOT parent.is_virtual)"
		}
		sets = append(sets, col+" = a."+col+" OR "+inherited)
	}
	return strings.Join(sets, ", ")
}()
