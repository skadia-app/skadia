SET LOCAL lock_timeout = '500ms';
LOCK TABLE public.osm_routes, public.osm_route_members IN ACCESS EXCLUSIVE MODE;
DROP TABLE IF EXISTS public.osm_routes_repair, public.osm_route_members_repair;

-- Preserve all rows. Dropping the columns also removes their indexes.
ALTER TABLE public.osm_routes DROP COLUMN source_region;
ALTER TABLE public.osm_route_members DROP COLUMN source_region;
ALTER TABLE public.osm_route_members RENAME TO osm_route_way_members;
