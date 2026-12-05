-- Remove the peaks_mvt and amenities_mvt tile functions. The tile server no
-- longer publishes them (services/martin/config.yaml) and the tables they read,
-- osm_peaks and osm_amenities, were replaced by osm_pois in the OSM schema
-- rewrite. That rewrite dropped the 3-argument signatures; these 4-argument
-- ones (with query_params) were left behind and fail when called.
DROP FUNCTION IF EXISTS peaks_mvt(INTEGER, INTEGER, INTEGER, JSON);
DROP FUNCTION IF EXISTS amenities_mvt(INTEGER, INTEGER, INTEGER, JSON);
