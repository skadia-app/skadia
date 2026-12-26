-- Older replacements of osm_ways may have no unique id or no id at all.
-- Matches left behind by a removal need not have a corresponding way.
DO $$
BEGIN
    IF EXISTS (
        SELECT FROM pg_index i
        JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
        WHERE i.indrelid = 'public.osm_ways'::regclass
          AND a.attname = 'id' AND NOT a.attisdropped
          AND i.indisunique AND i.indisvalid AND i.indimmediate
          AND i.indnkeyatts = 1 AND i.indpred IS NULL
    ) THEN
        ALTER TABLE public.heatmap_trail_matches
            ADD CONSTRAINT heatmap_trail_matches_way_id_fkey
            FOREIGN KEY (way_id) REFERENCES public.osm_ways(id) ON DELETE CASCADE NOT VALID;
    END IF;
END $$;
