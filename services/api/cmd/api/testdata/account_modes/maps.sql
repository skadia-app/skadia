-- The smallest map data that makes the functions on map data available: a
-- way and a summit next to the synthetic ride, and a tile of heights.
INSERT INTO osm_ways(osm_id,way_id,highway,surface,name,length_m,geom)
VALUES (1,1,'track','gravel','Synthetic way',5000,ST_GeomFromText('LINESTRING(1 1,1.0239 1.0478)',4326));
INSERT INTO osm_pois(osm_id,osm_type,name,category,type,subtype,ele,geom)
VALUES (1,'N','Synthetic summit','summit','peak','',540,ST_SetSRID(ST_MakePoint(1.01,1.02),4326));
INSERT INTO dem.raster_tiles(source,resolution_m,rast)
VALUES ('glo30',30,ST_AddBand(ST_MakeEmptyRaster(8,8,1,1.1,0.0125,-0.0125,0,0,4326),'32BF'::text,500,-9999));
