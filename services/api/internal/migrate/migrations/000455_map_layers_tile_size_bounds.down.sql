ALTER TABLE user_map_layers
    DROP CONSTRAINT IF EXISTS user_map_layers_bounds_check,
    DROP COLUMN IF EXISTS bounds_north,
    DROP COLUMN IF EXISTS bounds_east,
    DROP COLUMN IF EXISTS bounds_south,
    DROP COLUMN IF EXISTS bounds_west,
    DROP COLUMN IF EXISTS tile_size;
ALTER TABLE map_layers
    DROP CONSTRAINT IF EXISTS map_layers_bounds_check,
    DROP COLUMN IF EXISTS bounds_north,
    DROP COLUMN IF EXISTS bounds_east,
    DROP COLUMN IF EXISTS bounds_south,
    DROP COLUMN IF EXISTS bounds_west,
    DROP COLUMN IF EXISTS tile_size;
