-- All users share this cache. It now keeps the answers of each service apart:
-- endpoint is '' for the public service of the provider, else a hash of the
-- address a user entered. Which service the stored answers came from is not
-- known, so they are fetched again.
DELETE FROM reverse_geocode_cache;

ALTER TABLE reverse_geocode_cache
    ADD COLUMN IF NOT EXISTS endpoint TEXT NOT NULL DEFAULT '',
    DROP CONSTRAINT IF EXISTS reverse_geocode_cache_pkey,
    ADD CONSTRAINT reverse_geocode_cache_pkey PRIMARY KEY (lat_key, lng_key, provider, endpoint);
