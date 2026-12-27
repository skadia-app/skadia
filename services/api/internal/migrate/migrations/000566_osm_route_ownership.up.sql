SET LOCAL lock_timeout = '500ms';
LOCK TABLE public.osm_routes, public.osm_route_way_members IN ACCESS EXCLUSIVE MODE;
-- A repair may have copied the old layout and still be waiting to swap it in.
DROP TABLE IF EXISTS public.osm_routes_repair, public.osm_route_way_members_repair;

-- The old name must fail closed for writers that replace whole relations.
ALTER TABLE public.osm_route_way_members RENAME TO osm_route_members;
-- Only existing rows get the unknown origin. New writers must supply it.
ALTER TABLE public.osm_routes ADD COLUMN source_region text NOT NULL DEFAULT '';
ALTER TABLE public.osm_routes ALTER COLUMN source_region DROP DEFAULT;
ALTER TABLE public.osm_route_members ADD COLUMN source_region text NOT NULL DEFAULT '';
ALTER TABLE public.osm_route_members ALTER COLUMN source_region DROP DEFAULT;

CREATE INDEX idx_osm_routes_source_region ON public.osm_routes (source_region);
CREATE INDEX idx_osm_route_members_source_region ON public.osm_route_members (source_region);
