-- Base maps that draw their own summit names. The map overlays label their
-- summit markers only on base maps without own summit names, so the names
-- are not written twice. The flag is stored for every row and evaluated only
-- for role = 'base'.
ALTER TABLE map_layers
    ADD COLUMN IF NOT EXISTS labels_peaks BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE user_map_layers
    ADD COLUMN IF NOT EXISTS labels_peaks BOOLEAN NOT NULL DEFAULT false;

-- The seeded raster base maps 'osm', 'topo' and 'cyclosm' label peaks. Rows
-- whose URL no longer is the seeded default (for example customized via
-- direct SQL) may point at a different tile set and are left at false.
-- Existing user layers keep the default false.
UPDATE map_layers
SET labels_peaks = true
WHERE is_system = true
  AND source_kind = 'raster_tiles'
  AND (
       (key = 'osm'     AND url_template = 'https://tile.openstreetmap.org/{z}/{x}/{y}.png')
    OR (key = 'topo'    AND url_template = 'https://tile.opentopomap.org/{z}/{x}/{y}.png')
    OR (key = 'cyclosm' AND url_template = 'https://{switch:a,b,c}.tile-cyclosm.openstreetmap.fr/cyclosm/{z}/{x}/{y}.png')
  );
