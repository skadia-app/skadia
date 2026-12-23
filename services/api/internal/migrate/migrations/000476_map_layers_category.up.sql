-- The web interface groups maps by their category.
ALTER TABLE map_layers
    ADD COLUMN IF NOT EXISTS category TEXT NOT NULL DEFAULT 'other',
    DROP CONSTRAINT IF EXISTS map_layers_category_check,
    ADD CONSTRAINT map_layers_category_check
        CHECK (category IN ('topographic', 'aerial', 'relief', 'nature', 'hazards', 'weather', 'routes', 'other'));
-- The maps shipped with Skadia. One that an administrator has sorted stays there.
UPDATE map_layers
SET category = CASE key WHEN 'satellite' THEN 'aerial' ELSE 'topographic' END
WHERE is_system
  AND category = 'other'
  AND key IN ('osm', 'topo', 'cyclosm', 'satellite', 'dark', 'offline');
ALTER TABLE user_map_layers
    ADD COLUMN IF NOT EXISTS category TEXT NOT NULL DEFAULT 'other',
    DROP CONSTRAINT IF EXISTS user_map_layers_category_check,
    ADD CONSTRAINT user_map_layers_category_check
        CHECK (category IN ('topographic', 'aerial', 'relief', 'nature', 'hazards', 'weather', 'routes', 'other'));
