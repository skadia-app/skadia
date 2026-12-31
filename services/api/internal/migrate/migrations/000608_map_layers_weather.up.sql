-- Weather maps shipped with Skadia. Browsers load them directly from the map
-- service of the Deutscher Wetterdienst, and only after a user has switched them on
-- or opened their legend. An administrator can hide them for everybody with 'enabled'.
--
-- The address of a single layer is used instead of the one of the whole service:
-- the description with the times is then a few kilobytes instead of a megabyte.
--
-- A map that already has one of the keys belongs to an administrator and stays.
-- The maps come after all others. Later ones are drawn above earlier ones, so
-- the maps that cover everything come first.
INSERT INTO map_layers (
    key, role, name, source_kind, url_template, attribution, max_zoom, default_opacity,
    bounds_west, bounds_south, bounds_east, bounds_north,
    tile_size, time_mode, category, is_system, sort_order)
SELECT key, 'overlay', name, 'raster_tiles', url_template, attribution, max_zoom, default_opacity,
       west, south, east, north,
       512, 'wms', 'weather', true,
       (SELECT COALESCE(max(sort_order), 0) FROM map_layers) + place
FROM (VALUES
    (1, 'dwd_satellite', 'Satellite image',
     'https://maps.dwd.de/geoserver/dwd/Satellite_meteosat_1km_euat_rgb_day_hrv_and_night_ir108_3h/ows?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=Satellite_meteosat_1km_euat_rgb_day_hrv_and_night_ir108_3h&STYLES=&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/vnd.jpeg-png8&TRANSPARENT=TRUE&TIME={time}',
     'Quelle: <a href="https://www.dwd.de">Deutscher Wetterdienst</a>, enthält veränderte EUMETSAT-Meteosat-Daten, <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>',
     9, 80, -53.99, 23.0, 54.0, 76.99),
    (2, 'dwd_temperature_forecast', 'Temperature forecast',
     'https://maps.dwd.de/geoserver/dwd/Icon-eu_reg00625_fd_gl_T/ows?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=Icon-eu_reg00625_fd_gl_T&STYLES=&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=TRUE&TIME={time}',
     'Quelle: <a href="https://www.dwd.de">Deutscher Wetterdienst</a>, <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>',
     9, 60, -23.53, 29.47, 62.53, 70.53),
    (3, 'dwd_rain_forecast', 'Rain forecast',
     'https://maps.dwd.de/geoserver/dwd/Icon-eu_reg00625_fd_sl_TOTPREC01H/ows?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=Icon-eu_reg00625_fd_sl_TOTPREC01H&STYLES=&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=TRUE&TIME={time}',
     'Quelle: <a href="https://www.dwd.de">Deutscher Wetterdienst</a>, <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>',
     9, 70, -23.53, 29.47, 62.53, 70.53),
    (4, 'dwd_rain_radar', 'Rain radar',
     'https://maps.dwd.de/geoserver/dwd/Radar_rv_product_1x1km_ger/ows?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=Radar_rv_product_1x1km_ger&STYLES=&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=TRUE&TIME={time}',
     'Quelle: <a href="https://www.dwd.de">Deutscher Wetterdienst</a>, <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>',
     10, 80, 1.46, 45.68, 18.73, 56.22),
    (5, 'dwd_wind_forecast', 'Wind forecast',
     'https://maps.dwd.de/geoserver/dwd/Icon_reg025_fd_sl_UV10M/ows?SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=Icon_reg025_fd_sl_UV10M&STYLES=&CRS=EPSG:3857&BBOX={bbox-epsg-3857}&WIDTH={width}&HEIGHT={height}&FORMAT=image/png&TRANSPARENT=TRUE&TIME={time}',
     'Quelle: <a href="https://www.dwd.de">Deutscher Wetterdienst</a>, <a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>',
     14, 100, NULL::float8, NULL::float8, NULL::float8, NULL::float8)
) AS shipped (place, key, name, url_template, attribution, max_zoom, default_opacity, west, south, east, north)
ON CONFLICT (key) DO NOTHING;
