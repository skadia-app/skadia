package geodata

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// AdoptionVersion is the value recorded in geodata.adopted: the version of
// the adoption rules that ran.
const AdoptionVersion = "1"

// adoptionLockKey serialises adoption across instances
// (pg_advisory_xact_lock(hashtext(key))): the others wait and then find the
// marker.
const adoptionLockKey = "skadia.geodata.adopt"

// minUnknownExtent is the smallest edge of the bbox derived from the rows of
// a region the catalogue does not know.
const minUnknownExtent = 0.05

// legacyRegion is an osm_import_regions row as far as adoption reads it.
type legacyRegion struct {
	ID             string
	Label          string
	Status         string
	Categories     []string
	ReplicationURL *string
	Sequence       *int64
	DataDate       *time.Time
	ImportedAt     time.Time
	LastUpdatedAt  *time.Time
}

// AdoptionSkip names a region that adoption did not turn into an area.
type AdoptionSkip struct {
	RegionID string
	Reason   string
}

// Reasons of AdoptionSkip.
const (
	SkipNoRows     = "unknown region without rows"      // no catalogue bbox and no rows to derive one from
	SkipNoFeatures = "no rows and no grid feature"      // nothing to adopt for the area
	SkipInvalidID  = "region id is not a valid area id" // cannot become an area or source id
)

// AdoptionDrop names a feature the grid rule selected but this server does
// not offer.
type AdoptionDrop struct {
	AreaID  string
	Feature Feature
}

// Adoption is what adopting the existing installation writes: one source and
// one area per osm_import_regions row, and the cells found on the grids.
// It is computed read-only by PrepareAdoption and written by Write.
type Adoption struct {
	Sources   []Source
	Areas     []Area
	Inventory Inventory
	// Cells are, per area and kind, the desired cells of the area's bbox
	// and how many of them the scan found (Present, Total).
	Cells   map[string]map[CellKind]CellCounts
	Skipped []AdoptionSkip
	Dropped []AdoptionDrop
}

// AdoptEnv is what adoption needs besides the database.
type AdoptEnv struct {
	Dirs Dirs
	// Configured is the capability lookup of the adopting worker; features
	// whose capability is not configured are not adopted (osm_data is kept
	// when the area has rows, so that its rows stay removable). nil offers
	// every feature.
	Configured func(capability string) bool
	// Now is the time of the adoption (size_checked_at). Zero: time.Now.
	Now time.Time
}

// PrepareAdoption computes the adoption without writing anything. It reads
// only osm_import_regions, the OSM tables and the data directories, so it
// runs on a database that does not have the geodata tables yet (the dry run).
func PrepareAdoption(ctx context.Context, q Querier, env AdoptEnv) (Adoption, error) {
	now := env.Now
	if now.IsZero() {
		now = time.Now()
	}
	inv, err := ScanInventory(env.Dirs, ScanScope{})
	if err != nil {
		return Adoption{}, fmt.Errorf("inventory scan: %w", err)
	}
	regions, err := readLegacyRegions(ctx, q)
	if err != nil {
		return Adoption{}, err
	}
	regionTables, err := sourceRegionTables(ctx, q)
	if err != nil {
		return Adoption{}, err
	}
	var offered []Feature
	if env.Configured == nil {
		offered = AllFeatures
	} else {
		offered = OfferedFeatures(env.Configured)
	}

	out := Adoption{Inventory: inv, Cells: map[string]map[CellKind]CellCounts{}}
	for _, r := range regions {
		if !ValidID(r.ID) {
			out.Skipped = append(out.Skipped, AdoptionSkip{RegionID: r.ID, Reason: SkipInvalidID})
			continue
		}
		cat, inCatalog := osm.RegionByID(r.ID)
		src, err := adoptSource(r, cat, inCatalog, env.Dirs, now)
		if err != nil {
			return Adoption{}, err
		}
		out.Sources = append(out.Sources, src)

		hasRows, err := regionHasRows(ctx, q, regionTables, r.ID)
		if err != nil {
			return Adoption{}, err
		}
		var (
			bbox  BBox
			label string
		)
		if inCatalog {
			bbox, label = RegionBBox(cat), cat.Label
		} else {
			if !hasRows {
				out.Skipped = append(out.Skipped, AdoptionSkip{RegionID: r.ID, Reason: SkipNoRows})
				continue
			}
			ext, ok, err := regionRowExtent(ctx, q, r.ID)
			if err != nil {
				return Adoption{}, err
			}
			if !ok {
				out.Skipped = append(out.Skipped, AdoptionSkip{RegionID: r.ID, Reason: SkipNoRows})
				continue
			}
			bbox, label = widenExtent(ext), r.ID
		}

		cells := map[CellKind]CellCounts{}
		for _, f := range AllFeatures {
			kind, ok := f.CellKind()
			if !ok {
				continue
			}
			ids := CellIDsFor(kind, bbox)
			cells[kind] = CellCounts{Present: inv.Count(kind, ids), Total: len(ids)}
		}
		features, dropped := adoptFeatures(hasRows, cells, offered)
		for _, f := range dropped {
			out.Dropped = append(out.Dropped, AdoptionDrop{AreaID: r.ID, Feature: f})
		}
		if len(features) == 0 {
			out.Skipped = append(out.Skipped, AdoptionSkip{RegionID: r.ID, Reason: SkipNoFeatures})
			continue
		}
		out.Cells[r.ID] = cells
		out.Areas = append(out.Areas, adoptArea(r, src, bbox, label, features, hasRows))
	}
	return out, nil
}

// adoptFeatures applies the adoption rule: osm_data when the region has rows;
// every other feature when at least half of the desired cells of its kind are
// present; then the requirements. Features this server does not offer are
// dropped (with the features requiring them) and returned, except osm_data of
// a region with rows.
func adoptFeatures(hasRows bool, cells map[CellKind]CellCounts, offered []Feature) (features, dropped []Feature) {
	var fs []Feature
	if hasRows {
		fs = append(fs, FeatureOSMData)
	}
	for _, f := range AllFeatures {
		kind, ok := f.CellKind()
		if !ok {
			continue
		}
		c := cells[kind]
		if c.Total > 0 && 2*c.Present >= c.Total {
			fs = append(fs, f)
		}
	}
	fs = WithRequirements(fs)
	keep := offered
	if hasRows && !slices.Contains(keep, FeatureOSMData) {
		keep = append(slices.Clone(keep), FeatureOSMData)
	}
	features = restrictToOffered(fs, keep)
	for _, f := range fs {
		if !slices.Contains(features, f) {
			dropped = append(dropped, f)
		}
	}
	return features, dropped
}

func adoptSource(r legacyRegion, cat osm.Region, inCatalog bool, dirs Dirs, now time.Time) (Source, error) {
	s := Source{
		ID: r.ID, ReplicationURL: r.ReplicationURL, State: SourceKnown, Sequence: r.Sequence,
		SourceTimestamp: r.DataDate, PatchedAt: r.LastUpdatedAt,
	}
	if s.PatchedAt == nil {
		t := r.ImportedAt
		s.PatchedAt = &t
	}
	if inCatalog {
		s.PBFURL = cat.URL
		if cat.SizeMB > 0 {
			size := int64(cat.SizeMB) << 20
			s.SizeBytes = &size
		}
	}
	if dirs.OSM == "" {
		return s, nil
	}
	path, err := dirs.SourcePath(r.ID)
	if err != nil {
		return Source{}, err
	}
	size, _, ok, err := statFile(path)
	if err != nil {
		return Source{}, fmt.Errorf("source file of %s: %w", r.ID, err)
	}
	if ok {
		s.State = SourcePresent
		s.SizeBytes = &size
		checked := now
		s.SizeCheckedAt = &checked
	}
	return s, nil
}

func adoptArea(r legacyRegion, src Source, bbox BBox, label string, features []Feature, hasRows bool) Area {
	a := Area{
		ID: r.ID, Kind: AreaKindCatalog, Label: label, BBox: bbox, Features: features,
		Categories: adoptCategories(r.Categories), SourceIDs: []string{r.ID}, AutoUpdate: true,
		DesiredRev: 1, AppliedRev: 1,
	}
	derived := map[Feature]int64{}
	if hasRows {
		a.OSMGeneration, a.EnrichedGeneration = 1, 1
		a.OSMSourceTimestamp = r.DataDate
		a.OSMImportedSources = map[string]ImportedSource{
			src.ID: {Sequence: src.Sequence, SourceTimestamp: src.SourceTimestamp},
		}
		for _, f := range features {
			if f != FeatureOSMData {
				derived[f] = 1
			}
		}
	}
	if len(derived) > 0 {
		a.DerivedGeneration = derived
	}
	// The failed (or never finished) import concerns the map data; an area
	// adopted without rows has no osm_data and nothing to report.
	if hasRows && (r.Status == "failed" || r.Status == "importing") {
		a.LastError = &ErrorInfo{Code: CodeFailedBeforeAdoption, Step: "osm_import"}
	}
	return a
}

// adoptCategories keeps the stored categories as they are (an empty list
// stays "all"), in canonical order and without ids this version does not
// know. A list naming every category of this version becomes "all". A list
// naming none this version knows is kept as it was (sorted), so that the area
// stays an explicit selection that needs an admin's choice
// (CategoriesUnknown) instead of turning into "all".
func adoptCategories(stored []string) []string {
	if len(stored) == 0 {
		return []string{}
	}
	if known := EffectiveCategories(stored); len(known) > 0 {
		return storedSelection(known)
	}
	out := slices.Clone(stored)
	slices.Sort(out)
	return slices.Compact(out)
}

func widenExtent(b BBox) BBox {
	widen := func(lo, hi, minV, maxV float64) (float64, float64) {
		if hi-lo < minUnknownExtent {
			mid := (lo + hi) / 2
			lo, hi = mid-minUnknownExtent/2, mid+minUnknownExtent/2
		}
		return math.Max(minV, lo), math.Min(maxV, hi)
	}
	b.MinLon, b.MaxLon = widen(b.MinLon, b.MaxLon, -180, 180)
	b.MinLat, b.MaxLat = widen(b.MinLat, b.MaxLat, -90, 90)
	return b
}

func readLegacyRegions(ctx context.Context, q Querier) ([]legacyRegion, error) {
	rows, err := q.Query(ctx, `
		SELECT region_id, label, status, categories, replication_url, last_sequence_number::bigint,
		       data_date, imported_at, last_updated_at
		  FROM osm_import_regions ORDER BY region_id`)
	if err != nil {
		return nil, fmt.Errorf("read osm_import_regions: %w", err)
	}
	defer rows.Close()
	var out []legacyRegion
	for rows.Next() {
		var r legacyRegion
		if err := rows.Scan(&r.ID, &r.Label, &r.Status, &r.Categories, &r.ReplicationURL, &r.Sequence,
			&r.DataDate, &r.ImportedAt, &r.LastUpdatedAt); err != nil {
			return nil, fmt.Errorf("read osm_import_regions: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// sourceRegionTables lists the public tables with a source_region column.
func sourceRegionTables(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT c.table_name FROM information_schema.columns c
		  JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		 WHERE c.table_schema = 'public' AND c.column_name = 'source_region' AND t.table_type = 'BASE TABLE'
		 ORDER BY c.table_name`)
	if err != nil {
		return nil, fmt.Errorf("list region tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// regionHasRows reports whether any source_region table or osm_way_regions
// has a row of the region.
func regionHasRows(ctx context.Context, q Querier, tables []string, id string) (bool, error) {
	for _, t := range append(slices.Clone(tables), "") {
		var sql string
		if t == "" {
			sql = `SELECT EXISTS (SELECT 1 FROM osm_way_regions WHERE region_id = $1)`
		} else {
			sql = `SELECT EXISTS (SELECT 1 FROM ` + pgx.Identifier{"public", t}.Sanitize() + ` WHERE source_region = $1)`
		}
		var ok bool
		if err := q.QueryRow(ctx, sql, id).Scan(&ok); err != nil {
			return false, fmt.Errorf("rows of region %s in %s: %w", id, cmp.Or(t, "osm_way_regions"), err)
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// regionRowExtent returns the extent of the region's POIs and ways.
func regionRowExtent(ctx context.Context, q Querier, id string) (BBox, bool, error) {
	var minLon, minLat, maxLon, maxLat *float64
	err := q.QueryRow(ctx, `
		WITH e AS (
		    SELECT ST_Extent(geom)::geometry AS g FROM osm_pois WHERE source_region = $1
		    UNION ALL
		    SELECT ST_Extent(w.geom)::geometry FROM osm_way_regions r JOIN osm_ways w ON w.osm_id = r.osm_id
		     WHERE r.region_id = $1
		), u AS (SELECT ST_Extent(g)::geometry AS g FROM e WHERE g IS NOT NULL)
		SELECT ST_XMin(g), ST_YMin(g), ST_XMax(g), ST_YMax(g) FROM u`, id).
		Scan(&minLon, &minLat, &maxLon, &maxLat)
	if err != nil {
		return BBox{}, false, fmt.Errorf("extent of region %s: %w", id, err)
	}
	if minLon == nil || minLat == nil || maxLon == nil || maxLat == nil {
		return BBox{}, false, nil
	}
	return BBox{MinLon: *minLon, MinLat: *minLat, MaxLon: *maxLon, MaxLat: *maxLat}, true, nil
}

// Write stores the adoption: missing sources and areas are inserted (rows
// that exist are kept as they are), and the scanned cells are recorded with
// origin adopted. It does not set the adoption marker.
func (ad Adoption) Write(ctx context.Context, q Querier) error {
	for _, s := range ad.Sources {
		if _, err := GetSource(ctx, q, s.ID); err == nil {
			continue
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := UpsertSource(ctx, q, s); err != nil {
			return err
		}
	}
	for _, a := range ad.Areas {
		if err := InsertAreaRow(ctx, q, a); err != nil && !errors.Is(err, ErrAreaExists) {
			return err
		}
	}
	return RecordInventory(ctx, q, ad.Inventory, OriginAdopted)
}

// AdoptionResult is the outcome of Adopt.
type AdoptionResult struct {
	// Already is true when the installation had been adopted before; nothing
	// was written then.
	Already  bool
	Adoption Adoption
}

// Adopt adopts the existing installation once: under an advisory lock (other
// instances wait), unless geodata.adopted is set, it writes the adoption and
// sets the marker in one transaction. Adoption leaves no work pending: every
// area has applied_rev = desired_rev and no refresh flag, so it starts no
// run. Only a worker that mounts every geodata volume should call it.
func Adopt(ctx context.Context, db DB, env AdoptEnv) (AdoptionResult, error) {
	var res AdoptionResult
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, adoptionLockKey); err != nil {
			return fmt.Errorf("adoption lock: %w", err)
		}
		if _, ok, err := ReadAdopted(ctx, tx); err != nil {
			return err
		} else if ok {
			res.Already = true
			return nil
		}
		ad, err := PrepareAdoption(ctx, tx, env)
		if err != nil {
			return err
		}
		if err := ad.Write(ctx, tx); err != nil {
			return err
		}
		res.Adoption = ad
		return MarkAdopted(ctx, tx, AdoptionVersion)
	})
	if err != nil {
		return AdoptionResult{}, fmt.Errorf("geodata adoption: %w", err)
	}
	if !res.Already {
		logAdoption(res.Adoption)
	}
	return res, nil
}

func logAdoption(ad Adoption) {
	slog.Info("geodata: adopted the existing installation", "areas", len(ad.Areas), "sources", len(ad.Sources),
		"cells", len(ad.Inventory.Artifacts(OriginAdopted)))
	for _, s := range ad.Skipped {
		slog.Warn("geodata: region not adopted", "region", s.RegionID, "reason", s.Reason)
	}
	for _, d := range ad.Dropped {
		slog.Warn("geodata: feature not adopted, not offered on this server", "area", d.AreaID, "feature", d.Feature)
	}
}
