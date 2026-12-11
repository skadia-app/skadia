package geodata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// ---------------------------------------------------------------------------
// Errors of area creation with a code (422)
// ---------------------------------------------------------------------------

// AreaError is a rejected area with a machine-readable code: CodeBBoxInvalid,
// CodeNoSource or CodeSourcesInvalid, with the code's params. It wraps
// ErrInvalidArea.
type AreaError struct {
	Code    string
	Params  map[string]any
	Message string
}

func (e *AreaError) Error() string { return e.Message }

// Unwrap makes errors.Is(err, ErrInvalidArea) hold.
func (e *AreaError) Unwrap() error { return ErrInvalidArea }

// ---------------------------------------------------------------------------
// Rectangle ids
// ---------------------------------------------------------------------------

// RectangleIDPrefix starts every rectangle id. No catalogue id starts with
// it (the catalogue generator refuses one), so rectangle ids and their
// files never collide with a source.
const RectangleIDPrefix = "area-"

// NewRectangleID returns a new rectangle id: "area-" and 8 random hex
// characters.
func NewRectangleID() string {
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return RectangleIDPrefix + hex.EncodeToString(b[:])
}

// ---------------------------------------------------------------------------
// Source invariants
// ---------------------------------------------------------------------------

// sourceClasses are the catalogue classes a rectangle may take its data
// from. Collections and continents overlap them and are never sources.
var sourceClasses = []osm.RegionClass{osm.ClassCountry, osm.ClassTerritory, osm.ClassSubdivision}

// ValidateAreaSources checks the stored sources of an area against its kind:
// a catalogue area has exactly one source, itself; a rectangle has one or
// more distinct sources, each a catalogue entry of class country, territory
// or subdivision. A source the catalogue marks source_missing still passes:
// the refresh reports it as source_missing. The error is an *AreaError with
// CodeSourcesInvalid and params {area, reason}; the import steps turn it into
// their step error of the same code.
func ValidateAreaSources(a Area) error {
	invalid := func(reason string) error {
		return &AreaError{Code: CodeSourcesInvalid, Params: map[string]any{"area": a.ID, "reason": reason},
			Message: fmt.Sprintf("area %s: %s", a.ID, reason)}
	}
	switch a.Kind {
	case AreaKindCatalog:
		if len(a.SourceIDs) != 1 || a.SourceIDs[0] != a.ID {
			return invalid("a catalogue area has exactly one source, itself")
		}
	case AreaKindBBox:
		if len(a.SourceIDs) == 0 {
			return invalid("a rectangle needs at least one source")
		}
		for i, id := range a.SourceIDs {
			if slices.Contains(a.SourceIDs[:i], id) {
				return invalid("source " + id + " is listed twice")
			}
			r, ok := osm.RegionByID(id)
			if !ok {
				return invalid("source " + id + " is not in the catalogue")
			}
			if !slices.Contains(sourceClasses, r.Class) {
				return invalid("source " + id + " is a " + string(r.Class) + ", not a source")
			}
		}
	default:
		return invalid("unknown kind " + a.Kind)
	}
	return nil
}

// validateNewAreaSources is ValidateAreaSources for an area an admin adds,
// with the stricter rules of creation for a rectangle: its id carries the
// rectangle prefix and every source is an offered catalogue entry (not
// source_missing). A catalogue area's id is resolved through the catalogue
// by the caller (the handler offers only catalogue entries).
func validateNewAreaSources(n NewArea, sourceIDs []string) error {
	a := Area{ID: n.ID, Kind: n.Kind, SourceIDs: sourceIDs}
	if err := ValidateAreaSources(a); err != nil {
		return err
	}
	invalid := func(reason string) error {
		return &AreaError{Code: CodeSourcesInvalid, Params: map[string]any{"area": n.ID, "reason": reason},
			Message: fmt.Sprintf("area %s: %s", n.ID, reason)}
	}
	if n.Kind != AreaKindBBox {
		// The caller resolves a catalogue area through the catalogue.
		return nil
	}
	if !strings.HasPrefix(n.ID, RectangleIDPrefix) {
		return invalid("a rectangle id starts with " + RectangleIDPrefix)
	}
	for _, id := range sourceIDs {
		r, ok := osm.RegionByID(id)
		if !ok {
			return invalid("source " + id + " is not in the catalogue")
		}
		if r.SourceMissing {
			return invalid("source " + id + " no longer exists upstream")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Source choice of a rectangle
// ---------------------------------------------------------------------------

// SourceChoice is the result of ChooseSources: the catalogue ids the
// rectangle takes its data from (sorted) and the warnings of the choice
// (WarnOutsideCoverage, WarnSourceMissing, WarnApproximateBorder).
type SourceChoice struct {
	Sources  []string      `json:"sources"`
	Warnings []PlanWarning `json:"warnings"`
}

// coverTolerance is the share of a part that may stay uncovered for the
// part to count as covered (rules 2 and 4a of the source choice; 1 %).
const coverTolerance = 0.01

// maxSubdivisionSources is the largest number of subdivisions that stand in
// for their country's file (rule 2).
const maxSubdivisionSources = 2

// minPartShare is the share of the rectangle below which an intersection
// counts as empty (an edge or a corner touched by a polygon).
const minPartShare = 1e-9

// ChooseSources chooses the catalogue sources of a rectangle (validated by
// the caller):
//
//  1. Candidates are the entries of class country or territory whose
//     polygon intersects the rectangle; collections and continents never
//     are, nor source_missing entries. Such an entry adds WarnSourceMissing
//     when the chosen sources leave more than 1 % of the rectangle's part
//     inside its bbox uncovered.
//  2. A candidate country with subdivisions is replaced by its direct
//     subdivisions intersecting the rectangle when there are at most two and
//     their union together with the sources chosen for the other candidates
//     (never the country's own file) covers the country's part of the
//     rectangle (≤ 1 % uncovered); otherwise its own file stays. Countries
//     are decided largest polygon first, and a replacement stands only while
//     every replaced country stays covered (pickCountrySources). Only one
//     level is descended; a country below a country is not a subdivision.
//  3. A country whose file is present in geo_sources is kept as it is.
//  4. Nothing intersects: *AreaError CodeNoSource. A part of the rectangle
//     outside every chosen polygon (more than 1 %) adds WarnOutsideCoverage.
//     4a. A chosen source is dropped when the other chosen sources cover its
//     part of the rectangle (≤ 1 % uncovered), tried from the largest
//     download down: sources not on disk first, then by polygon area
//     (generated entries have no size, the polygon area stands in). A
//     source is never dropped while its country (sourceCountries: the
//     source's country ancestor, a territory's enclosing country, or the
//     source itself) is the country of no remaining source: a buffer of a
//     neighbour reaching over the border would otherwise leave that country
//     with neither a real boundary nor a catalogue shape.
//
// Two countries that both come only from subdivision files add
// WarnApproximateBorder (their border is the catalogue shape). Geometry runs
// in PostGIS on the GeoJSON polygons of the catalogue, each passed through
// ST_MakeValid (a few simplified polygons nest one part in another); candidates are
// prefiltered by their bbox, so an antimeridian part outside an entry's bbox
// is not seen.
func ChooseSources(ctx context.Context, q Querier, b BBox) (SourceChoice, error) {
	out := SourceChoice{Sources: []string{}, Warnings: []PlanWarning{}}
	var (
		cands    []osm.Region
		children = map[string][]osm.Region{}
		ids      []string
		missing  []osm.Region // source_missing entries whose bbox meets the rectangle
	)
	for _, r := range osm.Regions {
		if !RegionBBox(r).Intersects(b) {
			continue
		}
		switch r.Class {
		case osm.ClassCountry, osm.ClassTerritory:
			if r.SourceMissing {
				missing = append(missing, r)
				continue
			}
			cands = append(cands, r)
			ids = append(ids, r.ID)
		case osm.ClassSubdivision:
			if !r.SourceMissing && r.Parent != "" {
				children[r.Parent] = append(children[r.Parent], r)
				ids = append(ids, r.ID)
			}
		}
	}
	parts, err := rectangleParts(ctx, q, b, ids)
	if err != nil {
		return SourceChoice{}, err
	}
	present, err := presentSources(ctx, q)
	if err != nil {
		return SourceChoice{}, err
	}

	var live []osm.Region // candidates with a part of the rectangle
	for _, c := range cands {
		if parts[c.ID].share > minPartShare {
			live = append(live, c)
		}
	}
	picks, err := pickCountrySources(ctx, q, b, live, children, parts, present)
	if err != nil {
		return SourceChoice{}, err
	}
	var chosen []string
	viaSubdivisions := map[string]bool{} // country id → represented by subdivisions only
	for _, c := range live {
		if src := picks[c.ID]; len(src) != 1 || src[0] != c.ID {
			viaSubdivisions[c.ID] = true
		}
		for _, s := range picks[c.ID] {
			chosen = appendNew(chosen, s)
		}
	}
	if len(chosen) == 0 {
		return SourceChoice{}, &AreaError{Code: CodeNoSource, Params: map[string]any{},
			Message: "no catalogue source covers the rectangle"}
	}

	// Rule 4a: drop sources the others cover, largest download first.
	order := slices.Clone(chosen)
	slices.SortFunc(order, func(x, y string) int {
		if present[x] != present[y] {
			if present[x] {
				return 1
			}
			return -1
		}
		if ax, ay := parts[x].fullArea, parts[y].fullArea; ax != ay {
			if ax > ay {
				return -1
			}
			return 1
		}
		return strings.Compare(x, y)
	})
	countries := sourceCountries{q: q, of: map[string]string{}}
	for _, id := range order {
		if len(chosen) < 2 {
			break
		}
		others := slices.DeleteFunc(slices.Clone(chosen), func(o string) bool { return o == id })
		remains, err := countries.remains(ctx, id, others)
		if err != nil {
			return SourceChoice{}, err
		}
		if !remains {
			continue
		}
		share, err := uncoveredShare(ctx, q, b, id, others)
		if err != nil {
			return SourceChoice{}, err
		}
		if share <= coverTolerance {
			chosen = others
		}
	}
	slices.Sort(chosen)
	out.Sources = chosen

	outside, err := uncoveredShare(ctx, q, b, "", chosen)
	if err != nil {
		return SourceChoice{}, err
	}
	if outside > coverTolerance {
		out.Warnings = append(out.Warnings, PlanWarning{Code: WarnOutsideCoverage,
			Params: map[string]any{"percent": int(outside*100 + 0.5)}})
	}
	for _, r := range missing {
		// A vanished entry matters only where the chosen sources leave its
		// part of the rectangle uncovered (italy covers san-marino's).
		part := intersectBBox(b, RegionBBox(r))
		if part.MinLon >= part.MaxLon || part.MinLat >= part.MaxLat {
			continue
		}
		share, err := uncoveredShare(ctx, q, part, "", chosen)
		if err != nil {
			return SourceChoice{}, err
		}
		if share > coverTolerance {
			out.Warnings = append(out.Warnings, PlanWarning{Code: WarnSourceMissing,
				Params: map[string]any{"source": r.ID}})
		}
	}
	out.Warnings = append(out.Warnings, approximateBorders(chosen, viaSubdivisions)...)
	return out, nil
}

// eligibleSubdivisions applies rule 3 and the count limit of rule 2 to a
// candidate: its direct subdivisions with a part of the rectangle when there
// are one or two of them, the candidate is a country and its file is not on
// disk; nil otherwise (the candidate's own file is its source).
func eligibleSubdivisions(c osm.Region, kids []osm.Region, parts map[string]rectPart, present bool) []string {
	if c.Class != osm.ClassCountry || present {
		return nil
	}
	var subs []string
	for _, k := range kids {
		if k.Class == osm.ClassSubdivision && parts[k.ID].share > minPartShare {
			subs = append(subs, k.ID)
		}
	}
	if len(subs) > maxSubdivisionSources {
		return nil
	}
	return subs
}

// pickCountrySources applies rules 2 and 3: per candidate the sources that
// stand for it, its subdivisions or its own file. A country's subdivisions
// replace its file when its part of the rectangle is covered (≤ 1 %
// uncovered) by the union of those subdivisions and the sources picked for
// every other candidate (never its own file): a strip of the country's
// buffer lying in a neighbour is covered by that neighbour's source.
// Because the coverage of one country depends on the picks of the others,
// countries are switched one by one, largest polygon first (then by id), and
// a switch is kept only when every switched country, the new one included,
// is still covered under the picks that result. Each country is tried once:
// a later switch replaces a file by parts of it and so mostly takes coverage
// away, and the fixed order keeps the result deterministic.
func pickCountrySources(ctx context.Context, q Querier, b BBox, live []osm.Region,
	children map[string][]osm.Region, parts map[string]rectPart, present map[string]bool) (map[string][]string, error) {
	picks := map[string][]string{}
	subsOf := map[string][]string{}
	var order []osm.Region
	for _, c := range live {
		picks[c.ID] = []string{c.ID}
		if subs := eligibleSubdivisions(c, children[c.ID], parts, present[c.ID]); len(subs) > 0 {
			subsOf[c.ID] = subs
			order = append(order, c)
		}
	}
	slices.SortFunc(order, func(x, y osm.Region) int {
		if ax, ay := parts[x.ID].fullArea, parts[y.ID].fullArea; ax != ay {
			if ax > ay {
				return -1
			}
			return 1
		}
		return strings.Compare(x.ID, y.ID)
	})
	// covered reports whether country id's part is covered by its own picks
	// and the picks of the other candidates.
	covered := func(id string) (bool, error) {
		var cover []string
		for _, c := range live {
			cover = append(cover, picks[c.ID]...)
		}
		cover = slices.DeleteFunc(cover, func(s string) bool { return s == id })
		share, err := uncoveredShare(ctx, q, b, id, cover)
		if err != nil {
			return false, err
		}
		return share <= coverTolerance, nil
	}
	var switched []string
	for _, c := range order {
		picks[c.ID] = subsOf[c.ID]
		ok := true
		for _, id := range append(slices.Clone(switched), c.ID) {
			hold, err := covered(id)
			if err != nil {
				return nil, err
			}
			if !hold {
				ok = false
				break
			}
		}
		if ok {
			switched = append(switched, c.ID)
		} else {
			picks[c.ID] = []string{c.ID}
		}
	}
	return picks, nil
}

// approximateBorders warns for every pair of countries that both come only
// from subdivision files, named by their ISO codes (countries with other
// than one code get no catalogue shape and are left out).
func approximateBorders(chosen []string, viaSubdivisions map[string]bool) []PlanWarning {
	var codes []string
	for id := range viaSubdivisions {
		// Rule 4a may have dropped every subdivision of the country.
		if !slices.ContainsFunc(chosen, func(s string) bool {
			r, ok := osm.RegionByID(s)
			return ok && r.Parent == id && r.Class == osm.ClassSubdivision
		}) {
			continue
		}
		if code, ok := osm.RegionISO(id); ok {
			codes = append(codes, code)
		}
	}
	slices.Sort(codes)
	var warns []PlanWarning
	for i := range codes {
		for j := i + 1; j < len(codes); j++ {
			warns = append(warns, PlanWarning{Code: WarnApproximateBorder,
				Params: map[string]any{"a": codes[i], "b": codes[j]}})
		}
	}
	return warns
}

// enclosedTerritoryShare is the share of a territory's polygon that lies
// inside a country's polygon for the territory to count as part of that
// country (sourceCountries). The catalogue's territories have no country
// code; their polygons lie either almost wholly inside one country's (azores
// in portugal: 97 %) or mostly outside every country's (at most 24 %).
const enclosedTerritoryShare = 0.9

// sourceCountries resolves the country a source belongs to for rule 4a, with
// a cache per source choice.
type sourceCountries struct {
	q  Querier
	of map[string]string
}

// country returns the country of source id: its country (regionCountry:
// itself or its country ancestor); for a territory without a country code
// the country whose polygon encloses the territory's
// (enclosedTerritoryShare), whose file then holds the territory's data too;
// else the source itself.
func (s sourceCountries) country(ctx context.Context, id string) (string, error) {
	if c, ok := s.of[id]; ok {
		return c, nil
	}
	c := id
	if rc, ok := regionCountry(id); ok {
		c = rc.ID
	} else if r, ok := osm.RegionByID(id); ok && r.Class == osm.ClassTerritory && len(r.ISO) == 0 {
		enc, err := enclosingCountry(ctx, s.q, r)
		if err != nil {
			return "", err
		}
		if enc != "" {
			c = enc
		}
	}
	s.of[id] = c
	return c, nil
}

// remains reports whether the country of source id is the country of one of
// the others.
func (s sourceCountries) remains(ctx context.Context, id string, others []string) (bool, error) {
	c, err := s.country(ctx, id)
	if err != nil {
		return false, err
	}
	for _, o := range others {
		oc, err := s.country(ctx, o)
		if err != nil {
			return false, err
		}
		if oc == c {
			return true, nil
		}
	}
	return false, nil
}

// enclosingCountry returns the catalogue country whose polygon holds at
// least enclosedTerritoryShare of territory t's polygon; "" when none does.
func enclosingCountry(ctx context.Context, q Querier, t osm.Region) (string, error) {
	tp, ok := osm.RegionPolygon(t.ID)
	if !ok {
		return "", nil
	}
	var ids []string
	for _, r := range osm.Regions {
		if r.Class == osm.ClassCountry && RegionBBox(r).Intersects(RegionBBox(t)) {
			ids = append(ids, r.ID)
		}
	}
	have, polys := polygonsOf(ids)
	if len(have) == 0 {
		return "", nil
	}
	var id *string
	err := q.QueryRow(ctx, `
		WITH t AS (SELECT ST_MakeValid(ST_GeomFromGeoJSON($1::text)) AS g),
		     c AS (SELECT x.id, ST_MakeValid(ST_GeomFromGeoJSON(x.gj)) AS g FROM unnest($2::text[], $3::text[]) AS x(id, gj))
		SELECT c.id FROM c, t
		 WHERE ST_Intersects(c.g, t.g) AND ST_Area(t.g) > 0
		   AND ST_Area(ST_Intersection(c.g, t.g)) / ST_Area(t.g) >= $4
		 ORDER BY ST_Area(ST_Intersection(c.g, t.g)) DESC, c.id
		 LIMIT 1`, string(tp), have, polys, enclosedTerritoryShare).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("source choice: country enclosing %s: %w", t.ID, err)
	case id == nil:
		return "", nil
	}
	return *id, nil
}

// intersectBBox returns the common part of two boxes; an empty result has
// MinLon >= MaxLon or MinLat >= MaxLat.
func intersectBBox(a, b BBox) BBox {
	return BBox{MinLon: max(a.MinLon, b.MinLon), MinLat: max(a.MinLat, b.MinLat),
		MaxLon: min(a.MaxLon, b.MaxLon), MaxLat: min(a.MaxLat, b.MaxLat)}
}

func appendNew(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

// rectPart is the part of a catalogue polygon inside a rectangle.
type rectPart struct {
	share    float64 // area of the part / area of the rectangle
	fullArea float64 // area of the whole polygon (square degrees)
}

// polygonsOf returns the GeoJSON polygons of the ids that have one.
func polygonsOf(ids []string) (have, polys []string) {
	for _, id := range ids {
		if p, ok := osm.RegionPolygon(id); ok {
			have = append(have, id)
			polys = append(polys, string(p))
		}
	}
	return have, polys
}

// rectangleParts returns, per id with a polygon, the share of the rectangle
// its polygon covers and the polygon's own area.
func rectangleParts(ctx context.Context, q Querier, b BBox, ids []string) (map[string]rectPart, error) {
	out := map[string]rectPart{}
	have, polys := polygonsOf(ids)
	if len(have) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		WITH env AS (SELECT ST_MakeEnvelope($1, $2, $3, $4, 4326) AS g),
		     p AS (SELECT t.id, ST_MakeValid(ST_GeomFromGeoJSON(t.gj)) AS g FROM unnest($5::text[], $6::text[]) AS t(id, gj))
		SELECT p.id,
		       CASE WHEN ST_Intersects(p.g, env.g) THEN ST_Area(ST_Intersection(p.g, env.g)) / ST_Area(env.g) ELSE 0 END,
		       ST_Area(p.g)
		  FROM p, env`, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat, have, polys)
	if err != nil {
		return nil, fmt.Errorf("source choice: rectangle parts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id string
			p  rectPart
		)
		if err := rows.Scan(&id, &p.share, &p.fullArea); err != nil {
			return nil, fmt.Errorf("source choice: rectangle parts: %w", err)
		}
		out[id] = p
	}
	return out, rows.Err()
}

// uncoveredShare returns the share of target's part of the rectangle that
// the union of the others' parts leaves uncovered (0 for an empty part).
// An empty target means the rectangle itself.
func uncoveredShare(ctx context.Context, q Querier, b BBox, target string, others []string) (float64, error) {
	var targetPoly *string
	if target != "" {
		p, ok := osm.RegionPolygon(target)
		if !ok {
			return 0, nil
		}
		s := string(p)
		targetPoly = &s
	}
	_, polys := polygonsOf(others)
	if polys == nil {
		polys = []string{}
	}
	var share float64
	err := q.QueryRow(ctx, `
		WITH env AS (SELECT ST_MakeEnvelope($1, $2, $3, $4, 4326) AS g),
		     t AS (SELECT CASE WHEN $5::text IS NULL THEN env.g
		                       ELSE ST_Intersection(ST_MakeValid(ST_GeomFromGeoJSON($5::text)), env.g) END AS g FROM env),
		     o AS (SELECT ST_Union(ST_Intersection(ST_MakeValid(ST_GeomFromGeoJSON(x)), env.g)) AS g
		             FROM unnest($6::text[]) AS x, env)
		SELECT CASE WHEN ST_Area(t.g) = 0 THEN 0
		            WHEN o.g IS NULL THEN 1
		            ELSE ST_Area(ST_Difference(t.g, o.g)) / ST_Area(t.g) END
		  FROM t, o`, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat, targetPoly, polys).Scan(&share)
	if err != nil {
		return 0, fmt.Errorf("source choice: coverage of %q: %w", target, err)
	}
	return share, nil
}

// presentSources returns the ids of the sources on disk.
func presentSources(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.Query(ctx, `SELECT id FROM geo_sources WHERE state = 'present'`)
	if err != nil {
		return nil, fmt.Errorf("source choice: present sources: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// insideAreaWarnings warns when the rectangle lies completely inside a
// stored area: inside a catalogue area's polygon, or inside a rectangle
// area. areas are the areas that remain after the preview's changes.
func insideAreaWarnings(ctx context.Context, q Querier, b BBox, self string, areas []Area) ([]PlanWarning, error) {
	var warns []PlanWarning
	var catIDs []string
	for _, a := range areas {
		if a.ID == self {
			continue
		}
		switch a.Kind {
		case AreaKindBBox:
			o := a.BBox
			if o.MinLon <= b.MinLon && o.MinLat <= b.MinLat && o.MaxLon >= b.MaxLon && o.MaxLat >= b.MaxLat {
				warns = append(warns, PlanWarning{Code: WarnInsideArea, Params: map[string]any{"area": self, "inside": a.ID}})
			}
		case AreaKindCatalog:
			if RegionBBoxOf(a.ID).Intersects(b) {
				catIDs = append(catIDs, a.ID)
			}
		}
	}
	for _, id := range catIDs {
		if _, ok := osm.RegionPolygon(id); !ok {
			continue
		}
		share, err := uncoveredShare(ctx, q, b, "", []string{id})
		if err != nil {
			return nil, err
		}
		if share <= minPartShare {
			warns = append(warns, PlanWarning{Code: WarnInsideArea, Params: map[string]any{"area": self, "inside": id}})
		}
	}
	return warns, nil
}

// RegionBBoxOf returns the bbox of a catalogue region; the zero box for an
// unknown id.
func RegionBBoxOf(id string) BBox {
	r, ok := osm.RegionByID(id)
	if !ok {
		return BBox{}
	}
	return RegionBBox(r)
}
