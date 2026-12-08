package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// AdminLevelName is one administrative boundary that contains a point.
type AdminLevelName struct {
	Level int
	Name  string
}

// AdminArea is the administrative area of a point, from the boundaries of
// levels 4 to 8 that contain it.
type AdminArea struct {
	// Municipality is the deepest named boundary of levels 8, 7 and 6.
	Municipality string
	// State is the first-level subdivision: level 4, or level 5 where level
	// 4 is a Greek decentralized administration or missing.
	State string
	// Level5 and Level6 are the names of the boundaries of these levels.
	Level5, Level6 string
}

// greekDecentralizedAdminPrefix starts the names of the Greek decentralized
// administrations ("Αποκεντρωμένη Διοίκηση"), which sit at admin_level 4
// above the regions the user expects as state (admin_level 5).
const greekDecentralizedAdminPrefix = "Αποκεντρωμένη"

// FoldAdminLevels derives the administrative area from the boundaries that
// contain a point, ordered by admin_level descending.
//
// Admin-level conventions vary per country:
//
//	DE/AT/IT/CH/FR/ES: municipalities on level 8
//	GR:                municipalities (Δήμος) on level 7, level 8 is for
//	                   sub-units — without level 7 there is no city name
//	DE:                level 7 is Verbandsgemeinde (rarely used for display)
//
// The municipality is the first non-empty name at levels 8 > 7 > 6, the
// deepest matching municipality regardless of the country convention.
//
// State: levels 4 and 5 carry different meanings per country:
//
//	DE:   4 = Bundesland (state), 5 = Regierungsbezirk (sub-division)
//	CH:   4 = Kanton (state), 5 = Amtei / Verwaltungsregion (sub-canton)
//	GR:   4 = decentralized administration (bureaucratic, not the region
//	      the user expects), 5 = Περιφέρεια (the region)
//	Peru: 4 = Región (state), 5 = one outlier ("Lima Metropolitana")
//
// Level 4 is the state, except when it starts with the Greek decentralized
// administration prefix and level 5 exists; without level 4, level 5 is the
// state. Level 5 arrives before level 4 in the descending order.
func FoldAdminLevels(levels []AdminLevelName) AdminArea {
	var a AdminArea
	for _, l := range levels {
		switch l.Level {
		case 8, 7, 6:
			if a.Municipality == "" {
				a.Municipality = l.Name
			}
			if l.Level == 6 && a.Level6 == "" {
				a.Level6 = l.Name
			}
		case 5:
			a.Level5 = l.Name
		case 4:
			if strings.HasPrefix(l.Name, greekDecentralizedAdminPrefix) && a.Level5 != "" {
				a.State = a.Level5
			} else {
				a.State = l.Name
			}
		}
	}
	if a.State == "" && a.Level5 != "" {
		a.State = a.Level5
	}
	return a
}

// AdminAreasAt returns the administrative area of each point (lat, lng), in
// the order of the points, with one query for all points. It fails when
// osm_boundaries is absent.
func AdminAreasAt(ctx context.Context, q Querier, lats, lngs []float64) ([]AdminArea, error) {
	if len(lats) != len(lngs) {
		return nil, fmt.Errorf("admin areas: %d latitudes for %d longitudes", len(lats), len(lngs))
	}
	out := make([]AdminArea, len(lats))
	if len(lats) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		SELECT p.i, b.admin_level, b.name
		FROM unnest($1::float8[], $2::float8[]) WITH ORDINALITY AS p(lng, lat, i)
		JOIN osm_boundaries b
		  ON ST_Contains(b.geom, ST_SetSRID(ST_MakePoint(p.lng, p.lat), 4326))
		WHERE b.admin_level IN (4, 5, 6, 7, 8) AND b.name IS NOT NULL
		ORDER BY p.i, b.admin_level DESC`, lngs, lats)
	if err != nil {
		return nil, fmt.Errorf("admin areas: %w", err)
	}
	levels := make([][]AdminLevelName, len(lats))
	var i int64
	var l AdminLevelName
	if _, err := pgx.ForEachRow(rows, []any{&i, &l.Level, &l.Name}, func() error {
		if i >= 1 && int(i) <= len(levels) {
			levels[i-1] = append(levels[i-1], l)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("admin areas: %w", err)
	}
	for k := range levels {
		out[k] = FoldAdminLevels(levels[k])
	}
	return out, nil
}
