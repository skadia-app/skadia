-- The smallest map data that makes the functions on map data available: a
-- way and a summit next to the synthetic ride, a grid of ways for routes, a
-- lift, a forest off the ride and a tile of heights. No account gets the newer form of its gear
-- unasked.
INSERT INTO osm_ways(osm_id,way_id,highway,surface,name,length_m,geom)
VALUES (1,1,'track','gravel','Synthetic way',5000,ST_GeomFromText('LINESTRING(1 1,1.0239 1.0478)',4326));
INSERT INTO osm_ways(osm_id,way_id,highway,surface,length_m,geom)
SELECT 100 + i, 100 + i, 'track', 'gravel', 500, ST_SetSRID(CASE WHEN i < 50 THEN ST_MakeLine(p, ST_Translate(p, 0.005, 0)) ELSE ST_MakeLine(p, ST_Translate(p, 0, 0.005)) END, 4326)
FROM generate_series(0, 99) i, LATERAL (SELECT ST_MakePoint(1.5 + i % 7 * 0.005, 1.5 + i % 50 / 7 * 0.005) p) corner;
INSERT INTO osm_lifts(osm_id,name,aerialway,geom) VALUES (1,'Synthetic lift','gondola',ST_GeomFromText('LINESTRING(1.6 1.6,1.61 1.61)',4326));
INSERT INTO osm_pois(osm_id,osm_type,name,category,type,subtype,ele,geom)
VALUES (1,'N','Synthetic summit','summit','peak','',540,ST_SetSRID(ST_MakePoint(1.01,1.02),4326));
INSERT INTO osm_forests(osm_id,landuse,geom) VALUES (1,'forest',ST_MakeEnvelope(1.06,1.01,1.08,1.03,4326));
INSERT INTO dem.raster_tiles(source,resolution_m,rast)
VALUES ('glo30',30,ST_AddBand(ST_MakeEmptyRaster(8,8,1,1.1,0.0125,-0.0125,0,0,4326),'32BF'::text,500,-9999));
INSERT INTO server_settings(key,value) VALUES ('workshop.auto_takeover','false') ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;
