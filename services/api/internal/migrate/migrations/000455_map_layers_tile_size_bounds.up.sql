-- Edge length of the tile images and the area a map covers. Outside the area no
-- tiles are requested. The area is optional, needs all four sides and cannot
-- cross the date line; the latitudes end where the Web Mercator map does.
ALTER TABLE map_layers
    ADD COLUMN IF NOT EXISTS tile_size SMALLINT NOT NULL DEFAULT 256
        CONSTRAINT map_layers_tile_size_check CHECK (tile_size IN (256, 512)),
    ADD COLUMN IF NOT EXISTS bounds_west DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS bounds_south DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS bounds_east DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS bounds_north DOUBLE PRECISION,
    DROP CONSTRAINT IF EXISTS map_layers_bounds_check,
    ADD CONSTRAINT map_layers_bounds_check CHECK (
        num_nonnulls(bounds_west, bounds_south, bounds_east, bounds_north) IN (0, 4)
        AND bounds_west >= -180 AND bounds_west < bounds_east AND bounds_east <= 180
        AND bounds_south >= -85.0511 AND bounds_south < bounds_north AND bounds_north <= 85.0511
    );
ALTER TABLE user_map_layers
    ADD COLUMN IF NOT EXISTS tile_size SMALLINT NOT NULL DEFAULT 256
        CONSTRAINT user_map_layers_tile_size_check CHECK (tile_size IN (256, 512)),
    ADD COLUMN IF NOT EXISTS bounds_west DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS bounds_south DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS bounds_east DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS bounds_north DOUBLE PRECISION,
    DROP CONSTRAINT IF EXISTS user_map_layers_bounds_check,
    ADD CONSTRAINT user_map_layers_bounds_check CHECK (
        num_nonnulls(bounds_west, bounds_south, bounds_east, bounds_north) IN (0, 4)
        AND bounds_west >= -180 AND bounds_west < bounds_east AND bounds_east <= 180
        AND bounds_south >= -85.0511 AND bounds_south < bounds_north AND bounds_north <= 85.0511
    );
