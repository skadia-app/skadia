-- Without the column, answers of several services could not be told apart.
DELETE FROM reverse_geocode_cache;

ALTER TABLE reverse_geocode_cache
    DROP CONSTRAINT IF EXISTS reverse_geocode_cache_pkey,
    ADD CONSTRAINT reverse_geocode_cache_pkey PRIMARY KEY (lat_key, lng_key, provider);
ALTER TABLE reverse_geocode_cache
    DROP COLUMN IF EXISTS endpoint;
