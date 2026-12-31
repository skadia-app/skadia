-- Maps with one of the keys that Skadia has not shipped stay.
DELETE FROM map_layers
WHERE is_system
  AND key IN ('dwd_satellite', 'dwd_temperature_forecast', 'dwd_rain_forecast', 'dwd_rain_radar', 'dwd_wind_forecast')
  AND url_template LIKE 'https://maps.dwd.de/geoserver/dwd/%';
