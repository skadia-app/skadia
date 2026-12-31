package coverage

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/wkb"
	"golang.org/x/sync/errgroup"

	graphpkg "github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// ---------------------------------------------------------------------------
// Noise configuration
// ---------------------------------------------------------------------------

// NoiseSourceConfig controls whether a noise category is enabled and its decay buffer.
type NoiseSourceConfig struct {
	Enabled bool    `json:"enabled"`
	BufferM float64 `json:"buffer_m"`
}

// NoiseSettings holds per-category noise configuration (persisted in users.noise_settings).
type NoiseSettings struct {
	Road       NoiseSourceConfig `json:"road"`
	Rail       NoiseSourceConfig `json:"rail"`
	Air        NoiseSourceConfig `json:"air"`
	Wind       NoiseSourceConfig `json:"wind"`
	Shooting   NoiseSourceConfig `json:"shooting"`
	Military   NoiseSourceConfig `json:"military"`
	Industrial NoiseSourceConfig `json:"industrial"`
}

// DefaultNoiseSettings returns the default noise configuration.
func DefaultNoiseSettings() NoiseSettings {
	return NoiseSettings{
		Road:       NoiseSourceConfig{true, 500},
		Rail:       NoiseSourceConfig{true, 300},
		Air:        NoiseSourceConfig{true, 3000},
		Wind:       NoiseSourceConfig{true, 200},
		Shooting:   NoiseSourceConfig{false, 400},
		Military:   NoiseSourceConfig{true, 500},
		Industrial: NoiseSourceConfig{false, 200}, // disabled: landuse=industrial includes solar farms (not noise sources)
	}
}

// noiseOffsets maps each noise category to its Weber-Fechner offset parameter.
var noiseOffsets = map[string]float64{
	"road": 15, "rail": 25, "air": 100, "wind": 50,
	"shooting": 30, "military": 40, "industrial": 20,
}

// ---------------------------------------------------------------------------
// TileGrids — all coverage grids for one 1°×1° tile (map-based registry)
// ---------------------------------------------------------------------------

// TileGrids bundles all coverage grids built for a single tile.
// Uses a map-based registry instead of named fields for extensibility.
type TileGrids struct {
	Layers map[string]*CoverageGrid
}

func NewTileGrids() *TileGrids {
	return &TileGrids{Layers: make(map[string]*CoverageGrid)}
}

// MustGet returns the grid for the given layer. Panics with clear message if not found.
func (tg *TileGrids) MustGet(name string) *CoverageGrid {
	g, ok := tg.Layers[name]
	if !ok || g == nil {
		panic(fmt.Sprintf("coverage: layer %q not found in TileGrids", name))
	}
	return g
}

// Get returns the grid for the given layer, or nil if not present.
func (tg *TileGrids) Get(name string) *CoverageGrid {
	return tg.Layers[name]
}

// Set adds or replaces a grid in the registry.
func (tg *TileGrids) Set(name string, g *CoverageGrid) {
	tg.Layers[name] = g
}

// Release returns all grid buffers to the pool.
func (tg *TileGrids) Release() {
	for _, g := range tg.Layers {
		if g != nil {
			g.Release()
		}
	}
}

// ---------------------------------------------------------------------------
// buildGridsForTile
// ---------------------------------------------------------------------------

// forestCell is the value of a forest cell; every other cell of the layer
// holds 0.
const forestCell uint8 = 1

// protectedClasses lists the protection classes of the protected layer with
// the areas they are written for; 0 stands for no protection. Where areas
// overlap, the highest class stays.
var protectedClasses = []struct {
	clause string
	val    uint8
}{
	{"protect_class IN ('1','1a','1b')", 3},
	{"protect_class IN ('2','3','4')", 2},
	{"protect_class IS NOT NULL AND protect_class NOT IN ('1','1a','1b','2','3','4')", 1},
}

// layerMaxValue holds the highest cell value of the layers whose range
// ValueAt checks: the build writes no value above it into them.
var layerMaxValue = map[string]uint8{
	LayerForest:    forestCell,
	LayerProtected: highestProtectedClass(),
}

func highestProtectedClass() uint8 {
	var highest uint8
	for _, pc := range protectedClasses {
		highest = max(highest, pc.val)
	}
	return highest
}

func buildGridsForTile(ctx context.Context, pool *pgxpool.Pool, tileID uint32, ns NoiseSettings) (*TileGrids, *trafficInputs, error) {
	// 0.1° expansion so urbanization decay reaches into neighboring tiles.
	bbox := graphpkg.TileBBoxExpanded(tileID, 0.1)
	bound := tileBBoxToBound(bbox)
	env := tileBBoxToEnvelope(bbox)

	tg := NewTileGrids()

	// Medium grids (50 m) — sufficient for way-level aggregation, 4× less memory than 25m
	tg.Set(LayerForest, NewGrid(bound, 50))
	tg.Set(LayerLanduse, NewGrid(bound, 50))
	tg.Set(LayerWater, NewGrid(bound, 50))
	tg.Set(LayerRiverProximity, NewGrid(bound, 50))

	// Coarse grids (100 m)
	tg.Set(LayerProtected, NewGrid(bound, 100))
	tg.Set(LayerUrbanization, NewGrid(bound, 100))
	tg.Set(LayerNoise, NewGrid(bound, 100))

	// Phase 1: independent grids run concurrently — each goroutine writes to its
	// own CoverageGrid instance, so there are no data races.
	eg, egCtx := errgroup.WithContext(ctx)

	// Forest
	eg.Go(func() error {
		if err := rasterizePolygonsFromDB(egCtx, pool, tg.MustGet(LayerForest),
			fmt.Sprintf(`SELECT ST_AsBinary((ST_Dump(geom)).geom) FROM osm_forests WHERE geom && %s`, env),
			forestCell, false); err != nil {
			return fmt.Errorf("forest: %w", err)
		}
		return nil
	})

	// Water
	eg.Go(func() error {
		if err := rasterizePolygonsFromDB(egCtx, pool, tg.MustGet(LayerWater),
			fmt.Sprintf(`SELECT ST_AsBinary((ST_Dump(geom)).geom) FROM osm_waters WHERE geom && %s`, env),
			1, false); err != nil {
			return fmt.Errorf("water: %w", err)
		}
		return nil
	})

	// Landuse — 7 types combined into 1 query (C2)
	eg.Go(func() error {
		if err := rasterizeLanduseCombined(egCtx, pool, tg.MustGet(LayerLanduse), env); err != nil {
			return fmt.Errorf("landuse: %w", err)
		}
		return nil
	})

	// Protected areas — 3 sequential queries within one goroutine (same grid)
	eg.Go(func() error {
		for _, pc := range protectedClasses {
			if err := rasterizePolygonsFromDB(egCtx, pool, tg.MustGet(LayerProtected),
				fmt.Sprintf(`SELECT ST_AsBinary((ST_Dump(geom)).geom) FROM osm_boundaries WHERE %s AND geom && %s`, pc.clause, env),
				pc.val, true); err != nil {
				return fmt.Errorf("protected: %w", err)
			}
		}
		return nil
	})

	// River proximity
	eg.Go(func() error {
		if err := buildRiverProximityGrid(egCtx, pool, tg.MustGet(LayerRiverProximity), env); err != nil {
			return fmt.Errorf("river proximity: %w", err)
		}
		return nil
	})

	// Noise
	eg.Go(func() error {
		if err := buildNoiseGrid(egCtx, pool, tg.MustGet(LayerNoise), env, ns); err != nil {
			return fmt.Errorf("noise: %w", err)
		}
		return nil
	})

	if err := eg.Wait(); err != nil {
		return nil, nil, err
	}

	// Phase 2: Urbanization must run after Forest + Water (ApplyForestWaterOverride dependency).
	if err := buildUrbanizationGrid(ctx, pool, tg, env); err != nil {
		return nil, nil, fmt.Errorf("urbanization: %w", err)
	}

	// Phase 3: Traffic — reads LayerUrbanization.Bound (grid metadata only, not values)
	// and writes to LayerTraffic. Independent of urbanization cell values.
	tg.Set(LayerTraffic, NewGrid(bound, 100))
	trafficIn, err := buildTrafficInputs(ctx, pool, tg, env)
	if err != nil {
		return nil, nil, fmt.Errorf("traffic: %w", err)
	}

	return tg, trafficIn, nil
}

// ---------------------------------------------------------------------------
// Urbanization
// ---------------------------------------------------------------------------

func buildUrbanizationGrid(ctx context.Context, pool *pgxpool.Pool, tg *TileGrids, env string) error {
	q := fmt.Sprintf(`SELECT ST_AsBinary(geom), subtype,
		COALESCE(CASE WHEN tags->>'population' ~ '^\d+$'
			THEN (tags->>'population')::bigint END, 0)
		FROM osm_pois WHERE category = 'settlement' AND geom && %s`, env)
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var wkbBytes []byte
		var subtype string
		var pop int64
		if err := rows.Scan(&wkbBytes, &subtype, &pop); err != nil {
			return err
		}
		geom, err := wkb.Unmarshal(wkbBytes)
		if err != nil {
			continue
		}
		pt, ok := geom.(orb.Point)
		if !ok {
			continue
		}
		if pop <= 0 || !PopulationPlausible(subtype, pop) {
			pop = PopulationFallback(subtype)
		}
		if pop <= 0 {
			continue
		}
		ApplyUrbanizationDecay(tg.MustGet(LayerUrbanization), pt, pop)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Forest/water override — reduce urbanization where natural cover exists.
	ApplyForestWaterOverride(tg.MustGet(LayerUrbanization), tg.MustGet(LayerForest), tg.MustGet(LayerWater))
	return nil
}

// ---------------------------------------------------------------------------
// River proximity
// ---------------------------------------------------------------------------

func buildRiverProximityGrid(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, env string) error {
	// Rivers, streams, canals (line features)
	q1 := fmt.Sprintf(`SELECT ST_AsBinary(geom) FROM osm_waterways WHERE geom && %s`, env)
	if err := queryLineDecaySources(ctx, pool, g, q1, 165, 50); err != nil {
		return err
	}
	// Lake/reservoir shorelines (polygon boundaries as lines)
	q2 := fmt.Sprintf(`SELECT ST_AsBinary(ST_ExteriorRing((ST_Dump(geom)).geom)) FROM osm_waters WHERE geom && %s`, env)
	return queryLineDecaySources(ctx, pool, g, q2, 200, 50)
}

// ---------------------------------------------------------------------------
// Noise grid
// ---------------------------------------------------------------------------

func buildNoiseGrid(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, env string, ns NoiseSettings) error {
	// Road noise (line sources)
	if ns.Road.Enabled {
		q := fmt.Sprintf(`SELECT ST_AsBinary(geom) FROM osm_ways
			WHERE highway IN ('motorway','motorway_link','trunk','trunk_link','primary','primary_link','secondary','secondary_link')
			AND geom && %s`, env)
		if err := queryLineDecaySources(ctx, pool, g, q, ns.Road.BufferM, noiseOffsets["road"]); err != nil {
			return fmt.Errorf("noise road: %w", err)
		}
	}

	// Rail noise (line sources)
	if ns.Rail.Enabled {
		q := fmt.Sprintf(`SELECT ST_AsBinary(geom) FROM osm_railways WHERE geom && %s`, env)
		if err := queryLineDecaySources(ctx, pool, g, q, ns.Rail.BufferM, noiseOffsets["rail"]); err != nil {
			return fmt.Errorf("noise rail: %w", err)
		}
	}

	// Air, Wind, Shooting noise (point sources from osm_pois) — 3 queries → 1 (C3).
	// Only include enabled categories; if none are enabled skip the query entirely.
	{
		type poiCat struct {
			name    string
			bufferM float64
			offsetM float64
		}
		var poisCats []struct {
			name    string
			bufferM float64
			offsetM float64
		}
		if ns.Air.Enabled {
			poisCats = append(poisCats, poiCat{"aerodrome", ns.Air.BufferM, noiseOffsets["air"]})
		}
		if ns.Wind.Enabled {
			poisCats = append(poisCats, poiCat{"wind_turbine", ns.Wind.BufferM, noiseOffsets["wind"]})
		}
		if ns.Shooting.Enabled {
			poisCats = append(poisCats, poiCat{"shooting_range", ns.Shooting.BufferM, noiseOffsets["shooting"]})
		}
		if len(poisCats) > 0 {
			if err := queryPointNoiseSourcesCombined(ctx, pool, g, env, poisCats); err != nil {
				return fmt.Errorf("noise pois: %w", err)
			}
		}
	}

	// Military noise (polygon → centroid)
	if ns.Military.Enabled {
		q := fmt.Sprintf(`SELECT ST_AsBinary(ST_Centroid(geom)) FROM osm_landuse
			WHERE landuse = 'military' AND geom && %s`, env)
		if err := queryPointNoiseSources(ctx, pool, g, q, ns.Military.BufferM, noiseOffsets["military"]); err != nil {
			return fmt.Errorf("noise military: %w", err)
		}
	}

	// Industrial noise (polygon → centroid, only if area > 10000 m²)
	if ns.Industrial.Enabled {
		q := fmt.Sprintf(`SELECT ST_AsBinary(ST_Centroid(geom)) FROM osm_landuse
			WHERE landuse = 'industrial' AND ST_Area(geom::geography) > 10000
			AND geom && %s`, env)
		if err := queryPointNoiseSources(ctx, pool, g, q, ns.Industrial.BufferM, noiseOffsets["industrial"]); err != nil {
			return fmt.Errorf("noise industrial: %w", err)
		}
	}

	return nil
}

// ---------------------------------------------------------------------------
// Noise source query helpers (avoid defer-in-loop)
// ---------------------------------------------------------------------------

// queryPointNoiseSources reads WKB points and applies decay to g.
func queryPointNoiseSources(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, query string, bufferM, offsetM float64) error {
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var wkbBytes []byte
		if err := rows.Scan(&wkbBytes); err != nil {
			return err
		}
		geom, err := wkb.Unmarshal(wkbBytes)
		if err != nil {
			continue
		}
		pt, ok := geom.(orb.Point)
		if !ok {
			continue
		}
		ApplyNoiseDecay(g, pt, bufferM, offsetM)
	}
	return rows.Err()
}

// queryLineDecaySources reads WKB line strings and applies line decay to g.
func queryLineDecaySources(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, query string, bufferM, offsetM float64) error {
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var wkbBytes []byte
		if err := rows.Scan(&wkbBytes); err != nil {
			return err
		}
		geom, err := wkb.Unmarshal(wkbBytes)
		if err != nil {
			continue
		}
		ls, ok := geom.(orb.LineString)
		if !ok {
			continue
		}
		ApplyNoiseDecayLine(g, ls, bufferM, offsetM)
	}
	return rows.Err()
}

// ---------------------------------------------------------------------------
// Helper: coordinate conversion
// ---------------------------------------------------------------------------

// tileBBoxToBound converts a TileBBox [minLat, minLon, maxLat, maxLon] to orb.Bound.
// orb.Bound uses {lon, lat} (X=lon, Y=lat).
func tileBBoxToBound(bbox [4]float64) orb.Bound {
	return orb.Bound{
		Min: orb.Point{bbox[1], bbox[0]}, // lon, lat
		Max: orb.Point{bbox[3], bbox[2]}, // lon, lat
	}
}

// tileBBoxToEnvelope returns an ST_MakeEnvelope SQL string for a bbox.
func tileBBoxToEnvelope(bbox [4]float64) string {
	// ST_MakeEnvelope(xmin, ymin, xmax, ymax, srid)
	// xmin=minLon, ymin=minLat, xmax=maxLon, ymax=maxLat
	return fmt.Sprintf("ST_MakeEnvelope(%f, %f, %f, %f, 4326)",
		bbox[1], bbox[0], bbox[3], bbox[2])
}

// ---------------------------------------------------------------------------
// Helper: rasterize polygons from DB
// ---------------------------------------------------------------------------

// rasterizeLanduseCombined fetches all 7 landuse types in one query and
// dispatches to RasterizePolygon per type (C2 optimisation: 7 queries → 1).
// ST_Dump decomposes MultiPolygon → simple Polygon before returning WKB.
func rasterizeLanduseCombined(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, env string) error {
	landuseMap := map[string]uint8{
		"farmland": 2, "residential": 3, "industrial": 4,
		"commercial": 5, "quarry": 6, "military": 7, "landfill": 8,
	}
	q := fmt.Sprintf(`SELECT landuse, ST_AsBinary((ST_Dump(geom)).geom) FROM osm_landuse
		WHERE landuse IN ('farmland','residential','industrial','commercial','quarry','military','landfill')
		AND geom && %s`, env)
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var landuse string
		var wkbBytes []byte
		if err := rows.Scan(&landuse, &wkbBytes); err != nil {
			return err
		}
		val, ok := landuseMap[landuse]
		if !ok {
			continue
		}
		geom, err := wkb.Unmarshal(wkbBytes)
		if err != nil {
			continue
		}
		poly, ok := geom.(orb.Polygon)
		if !ok {
			continue
		}
		RasterizePolygon(g, poly, val)
	}
	return rows.Err()
}

// queryPointNoiseSourcesCombined fetches multiple osm_pois categories in one
// query and dispatches ApplyNoiseDecay with per-category buffer/offset (C3).
func queryPointNoiseSourcesCombined(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, env string,
	categories []struct {
		name    string
		bufferM float64
		offsetM float64
	},
) error {
	// Build IN clause and per-category lookup maps.
	inNames := make([]string, len(categories))
	bufferByName := make(map[string]float64, len(categories))
	offsetByName := make(map[string]float64, len(categories))
	for i, c := range categories {
		inNames[i] = "'" + c.name + "'"
		bufferByName[c.name] = c.bufferM
		offsetByName[c.name] = c.offsetM
	}
	inClause := strings.Join(inNames, ",")

	q := fmt.Sprintf(`SELECT category, COALESCE(subtype, ''), ST_AsBinary(geom) FROM osm_pois
		WHERE category IN (%s) AND geom && %s`, inClause, env)
	rows, err := pool.Query(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var category, subtype string
		var wkbBytes []byte
		if err := rows.Scan(&category, &subtype, &wkbBytes); err != nil {
			return err
		}
		// Aerodrome: skip gliding fields (matches original per-category WHERE clause).
		if category == "aerodrome" && subtype == "gliding" {
			continue
		}
		bufferM, ok := bufferByName[category]
		if !ok {
			continue
		}
		offsetM := offsetByName[category]
		geom, err := wkb.Unmarshal(wkbBytes)
		if err != nil {
			continue
		}
		pt, ok := geom.(orb.Point)
		if !ok {
			continue
		}
		ApplyNoiseDecay(g, pt, bufferM, offsetM)
	}
	return rows.Err()
}

// rasterizePolygonsFromDB streams WKB polygons from a query and rasterizes each one.
// If useMax is true, uses RasterizePolygonMax (max-write semantics).
func rasterizePolygonsFromDB(ctx context.Context, pool *pgxpool.Pool, g *CoverageGrid, query string, val uint8, useMax bool) error {
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var wkbBytes []byte
		if err := rows.Scan(&wkbBytes); err != nil {
			return err
		}
		geom, err := wkb.Unmarshal(wkbBytes)
		if err != nil {
			continue
		}
		poly, ok := geom.(orb.Polygon)
		if !ok {
			continue
		}
		if useMax {
			RasterizePolygonMax(g, poly, val)
		} else {
			RasterizePolygon(g, poly, val)
		}
	}
	return rows.Err()
}
