-- Lookup index for country boundaries.
--
-- Country boundaries (osm_boundaries rows with admin_level = 2) are polygons
-- with up to hundreds of thousands of vertices. Testing an activity track or
-- a point against the whole polygon costs up to seconds of CPU per lookup.
-- The API keeps a derived index per country row that decides most lookups
-- from small rows and leaves the rest to the exact test on the whole
-- boundary (osm/country_boundary_index.go):
--
--   * edges: the boundary rings cut into runs of consecutive original
--     vertices; together exactly the segments of the boundary, no new
--     coordinates;
--   * cells: a tree of cells over the boundary's bounding box; a cell is stored
--     as inside (it keeps a margin to the boundary and lies inside the
--     country) or as a boundary cell (near the boundary, decided exactly).
--
-- The index is filled at runtime, not by this migration: osm_boundaries is
-- rewritten by OSM imports, region removal and table repair, and an import
-- can recreate the table. An index row belongs to exactly one row version of
-- osm_boundaries; lookups use it only while that version is the visible row,
-- and test every other country row exactly.

CREATE TABLE IF NOT EXISTS public.osm_country_boundary_sources (
    boundary_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Identity of the row version (osm/country_boundary_index.go): the
    -- cluster's system identifier, the relfilenode of osm_boundaries, the
    -- ctid and the xmin, as a number (xid has no ordering operators, which
    -- the unique constraint needs).
    cluster_id  BIGINT NOT NULL,
    row_file    OID NOT NULL,
    row_ctid    TID NOT NULL,
    row_xmin    BIGINT NOT NULL,
    osm_id      BIGINT,
    -- Box2D of the row's geometry, which lookups return for matched rows.
    min_lon     DOUBLE PRECISION,
    min_lat     DOUBLE PRECISION,
    max_lon     DOUBLE PRECISION,
    max_lat     DOUBLE PRECISION,
    -- exact_only rows have no edges and cells: lookups test the whole
    -- boundary (geometry not suited for the index, or its copy or build
    -- failed; failed rows carry failed_at and are tried again later).
    exact_only  BOOLEAN NOT NULL DEFAULT false,
    failed_at   TIMESTAMPTZ,
    last_error  TEXT,
    built_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- One index row per row version; lookups join on it.
    CONSTRAINT osm_country_boundary_sources_row_key UNIQUE (row_file, row_ctid, row_xmin)
);

CREATE TABLE IF NOT EXISTS public.osm_country_boundary_edges (
    boundary_id BIGINT NOT NULL
        REFERENCES public.osm_country_boundary_sources (boundary_id) ON DELETE CASCADE,
    geom        GEOMETRY(LineString, 4326) NOT NULL
);

CREATE TABLE IF NOT EXISTS public.osm_country_boundary_cells (
    boundary_id BIGINT NOT NULL
        REFERENCES public.osm_country_boundary_sources (boundary_id) ON DELETE CASCADE,
    inside      BOOLEAN NOT NULL,
    geom        GEOMETRY(Polygon, 4326) NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_osm_country_boundary_edges_geom
    ON public.osm_country_boundary_edges USING GIST (geom);
CREATE INDEX IF NOT EXISTS idx_osm_country_boundary_edges_boundary
    ON public.osm_country_boundary_edges (boundary_id);
CREATE INDEX IF NOT EXISTS idx_osm_country_boundary_cells_geom
    ON public.osm_country_boundary_cells USING GIST (geom);
CREATE INDEX IF NOT EXISTS idx_osm_country_boundary_cells_boundary
    ON public.osm_country_boundary_cells (boundary_id);
