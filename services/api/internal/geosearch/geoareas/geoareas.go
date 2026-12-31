// Package geoareas implements geosearch.AreaResolver on the boundary and
// settlement data of the map database.
package geoareas

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
)

// Resolver describes search results and resolves localities. It reads
// osm_boundaries, so it runs on the main connection, not on the read-only
// role of the agent's search queries.
type Resolver struct {
	// Q runs the queries: the main pool, or a transaction in tests.
	Q database.Querier
	// Country returns the country containing a point (nil when unknown).
	Country func(ctx context.Context, lat, lng float64) (*database.CountryBoundary, error)
}

// New returns a resolver on db.
func New(db *database.DB) *Resolver {
	return &Resolver{Q: db.Pool, Country: db.CountryAtPoint}
}

var _ geosearch.AreaResolver = (*Resolver)(nil)

// Radii of the area of a locality without a municipality boundary of the
// same name, by OSM place type. Many cities lie in no level 7 or 8
// boundary of their name (city-states, cities split into districts), so a
// city gets a radius that covers a large city.
const (
	cityRadiusM    = 15000
	townRadiusM    = 5000
	defaultRadiusM = 3000
)

// maxLocalityRows bounds the settlements read for one locality name; the
// most common names have a few hundred.
const maxLocalityRows = 2000

// localitySettlements selects the settlements with a name; $1 is the name.
// The conditions imply the predicate of idx_osm_pois_place_name_lower.
var localitySettlements = `
	SELECT name, COALESCE(subtype, ''),
	       ` + pois.CoordinatesSQL + `,
	       ` + geosearch.PopulationSQL + `, osm_id,
	       ST_Distance(geom::geography, ST_Point($3::float8,$4::float8,4326)::geography),
	       ` + geosearch.ObjectKindSQL + `, ` + geosearch.GeometryKindSQL + `
	FROM osm_pois p
	WHERE name IS NOT NULL AND ` + geosearch.PlaceCategoriesSQL + ` AND category = 'settlement'
	  AND lower(name) COLLATE "C" = lower($1) AND name = $2
	ORDER BY osm_id
	LIMIT ` + strconv.Itoa(maxLocalityRows)

// LocalityCandidates implements geosearch.AreaResolver.
func (r *Resolver) LocalityCandidates(ctx context.Context, name string, near *geosearch.Point) (geosearch.LocalityCandidates, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return geosearch.LocalityCandidates{}, nil
	}
	// The exact names, ignoring case (several spellings can exist).
	const exactNames = `
		SELECT DISTINCT name FROM osm_pois
		WHERE name IS NOT NULL AND ` + geosearch.PlaceCategoriesSQL + ` AND category = 'settlement'
		  AND lower(name) COLLATE "C" = lower($1)
		LIMIT 10`
	names, err := r.names(ctx, exactNames, name)
	if err != nil {
		return geosearch.LocalityCandidates{}, err
	}
	exact := len(names) > 0
	if !exact {
		// The names that start with the locality; only one may, its
		// spellings in other case count as the same name.
		prefixes, err := r.names(ctx, `
			SELECT DISTINCT lower(name) COLLATE "C" FROM osm_pois
			WHERE name IS NOT NULL AND `+geosearch.PlaceCategoriesSQL+` AND category = 'settlement'
			  AND lower(name) COLLATE "C" >= lower($1) AND lower(name) COLLATE "C" < lower($1) || chr(1114111)
			LIMIT 2`, name)
		if err != nil {
			return geosearch.LocalityCandidates{}, err
		}
		if len(prefixes) > 1 {
			return geosearch.LocalityCandidates{Ambiguous: true}, nil
		}
		if len(prefixes) == 1 {
			if names, err = r.names(ctx, exactNames, prefixes[0]); err != nil {
				return geosearch.LocalityCandidates{}, err
			}
		}
	}
	out := geosearch.LocalityCandidates{Exact: exact}
	var lng, lat *float64
	if near != nil {
		lng, lat = &near.Lng, &near.Lat
	}
	for _, n := range names {
		rows, err := r.Q.Query(ctx, localitySettlements, n, n, lng, lat)
		if err != nil {
			return geosearch.LocalityCandidates{}, fmt.Errorf("locality settlements: %w", err)
		}
		var c geosearch.LocalityCandidate
		if _, err := pgx.ForEachRow(rows, []any{&c.Name, &c.Subtype, &c.Lat, &c.Lng, &c.Population, &c.OsmID, &c.DistanceM, &c.Object.Kind, &c.Object.Geometry}, func() error {
			c.Object.OsmID = c.OsmID
			out.Places = append(out.Places, c)
			return nil
		}); err != nil {
			return geosearch.LocalityCandidates{}, fmt.Errorf("locality settlements: %w", err)
		}
	}
	return out, nil
}

func (r *Resolver) names(ctx context.Context, sql, name string) ([]string, error) {
	rows, err := r.Q.Query(ctx, sql, name)
	if err != nil {
		return nil, fmt.Errorf("locality names: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("locality names: %w", err)
	}
	return names, nil
}

// LocalityArea implements geosearch.AreaResolver: per place the deepest
// boundary of level 8, 7 or 6 that contains it and has its name, otherwise
// a circle around it; the union of these areas as WKB.
func (r *Resolver) LocalityArea(ctx context.Context, places []geosearch.LocalityCandidate) ([]byte, error) {
	if len(places) == 0 {
		return nil, nil
	}
	lats, lngs := make([]float64, len(places)), make([]float64, len(places))
	names, radii := make([]string, len(places)), make([]float64, len(places))
	for i, p := range places {
		lats[i], lngs[i], names[i] = p.Lat, p.Lng, p.Name
		switch p.Subtype {
		case "city":
			radii[i] = cityRadiusM
		case "town":
			radii[i] = townRadiusM
		default:
			radii[i] = defaultRadiusM
		}
	}
	circle := `ST_Buffer(ST_SetSRID(ST_MakePoint(p.lng, p.lat), 4326)::geography, p.radius)::geometry`
	area := func(geom string) ([]byte, error) {
		var wkb []byte
		err := r.Q.QueryRow(ctx, `
			SELECT ST_AsBinary(ST_Union(`+geom+`))
			FROM unnest($1::float8[], $2::float8[], $3::text[], $4::float8[]) AS p(lng, lat, name, radius)`,
			lngs, lats, names, radii).Scan(&wkb)
		return wkb, err
	}
	wkb, err := area(`COALESCE(
		    (SELECT b.geom FROM osm_boundaries b
		     WHERE ST_Contains(b.geom, ST_SetSRID(ST_MakePoint(p.lng, p.lat), 4326))
		       AND b.admin_level IN (6, 7, 8) AND lower(b.name) = lower(p.name)
		     ORDER BY b.admin_level DESC
		     LIMIT 1),
		    ` + circle + `)`)
	if err != nil && ctx.Err() == nil {
		// Without boundary data the circles still limit the search.
		slog.Warn("locality area: boundaries unavailable, using radius", "error", err)
		wkb, err = area(circle)
	}
	if err != nil {
		return nil, fmt.Errorf("locality area: %w", err)
	}
	return wkb, nil
}

// localityMaxDistanceM: a street shows the nearest settlement as locality
// when it lies within this distance.
const localityMaxDistanceM = 1500

// Areas implements geosearch.AreaResolver.
func (r *Resolver) Areas(ctx context.Context, points []geosearch.AreaPoint) ([]*geosearch.Area, error) {
	lats, lngs := make([]float64, len(points)), make([]float64, len(points))
	for i, p := range points {
		lats[i], lngs[i] = p.Lat, p.Lng
	}
	// Each part is looked up on its own; a part that fails (missing
	// boundary data, for example) leaves its fields empty.
	admin, err := database.AdminAreasAt(ctx, r.Q, lats, lngs)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.Warn("areas: admin areas unavailable", "error", err)
		admin = make([]database.AdminArea, len(points))
	}
	localities, err := r.localities(ctx, points)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.Warn("areas: localities unavailable", "error", err)
		localities = make([]string, len(points))
	}
	out := make([]*geosearch.Area, len(points))
	countryFailed := false
	for i, p := range points {
		a := &geosearch.Area{Municipality: admin[i].Municipality, State: admin[i].State}
		if r.Country != nil && !countryFailed {
			if c, err := r.Country(ctx, p.Lat, p.Lng); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				slog.Warn("areas: country unavailable", "error", err)
				countryFailed = true
			} else if c != nil {
				a.Country, a.CountryCode = c.Name, c.Code
			}
		}
		a.District = district(admin[i], a.CountryCode)
		if l := localities[i]; l != "" && l != a.Municipality {
			a.Locality = l
		}
		if *a == (geosearch.Area{}) {
			continue
		}
		out[i] = a
	}
	return out, nil
}

// district is the county-like area between municipality and state: level 6
// when it is not the municipality itself, otherwise level 5 when it is not
// the state and the country uses it for a county-like area (in Germany and
// Switzerland level 5 is an administrative region above the counties).
func district(a database.AdminArea, countryCode string) string {
	if a.Level6 != "" && a.Level6 != a.Municipality {
		return a.Level6
	}
	if a.Level6 == "" && a.Level5 != "" && a.Level5 != a.State && a.Level5 != a.Municipality &&
		countryCode != "DE" && countryCode != "CH" {
		return a.Level5
	}
	return ""
}

// localities returns, for each street point, the name of the nearest
// settlement (not a single dwelling) within localityMaxDistanceM.
func (r *Resolver) localities(ctx context.Context, points []geosearch.AreaPoint) ([]string, error) {
	out := make([]string, len(points))
	var idx []int64
	var lats, lngs []float64
	for i, p := range points {
		if p.Street {
			idx = append(idx, int64(i))
			lats, lngs = append(lats, p.Lat), append(lngs, p.Lng)
		}
	}
	if len(idx) == 0 {
		return out, nil
	}
	rows, err := r.Q.Query(ctx, `
		SELECT p.i, s.name
		FROM unnest($1::bigint[], $2::float8[], $3::float8[]) AS p(i, lng, lat)
		CROSS JOIN LATERAL (
		    SELECT name, geom FROM osm_pois
		    WHERE category = 'settlement' AND name IS NOT NULL
		      AND subtype IS DISTINCT FROM 'isolated_dwelling'
		    ORDER BY geom <-> ST_SetSRID(ST_MakePoint(p.lng, p.lat), 4326)
		    LIMIT 1
		) s
		WHERE ST_DWithin(s.geom::geography, ST_SetSRID(ST_MakePoint(p.lng, p.lat), 4326)::geography, $4)`,
		idx, lngs, lats, float64(localityMaxDistanceM))
	if err != nil {
		return nil, fmt.Errorf("area localities: %w", err)
	}
	var i int64
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&i, &name}, func() error {
		if i >= 0 && int(i) < len(out) {
			out[i] = name
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("area localities: %w", err)
	}
	return out, nil
}

// CountryCode implements geosearch.AreaResolver.
func (r *Resolver) CountryCode(ctx context.Context, p geosearch.Point) (string, error) {
	if r.Country == nil {
		return "", nil
	}
	c, err := r.Country(ctx, p.Lat, p.Lng)
	if err != nil || c == nil {
		return "", err
	}
	return c.Code, nil
}
