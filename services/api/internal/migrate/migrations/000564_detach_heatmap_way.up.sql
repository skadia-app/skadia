-- An import assigns fresh row IDs. Keep historical matches when a way
-- is removed, including when the import replaces the entire empty table.
ALTER TABLE public.heatmap_trail_matches
    DROP CONSTRAINT IF EXISTS heatmap_trail_matches_way_id_fkey;
