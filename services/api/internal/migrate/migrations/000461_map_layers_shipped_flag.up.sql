-- is_system now marks the maps Skadia ships. Maps created by an administrator
-- were stored with the flag as well, so nobody could correct their address or
-- delete them. 'local' counts as shipped only with its original address.
UPDATE map_layers
SET is_system = false
WHERE is_system
  AND key NOT IN ('osm', 'topo', 'cyclosm', 'satellite', 'dark', 'offline')
  AND NOT (key = 'local' AND style_url IS NOT DISTINCT FROM '/api/v1/tiles/style.json');
