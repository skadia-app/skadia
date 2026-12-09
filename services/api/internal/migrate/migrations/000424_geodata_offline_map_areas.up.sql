-- Offline map per area: the area feature offline_map carries the area's
-- detail level (the max zoom of its tiles in the offline map), and the row
-- action "Aktualisieren" asks for the area's offline cells to be rebuilt
-- from the newest served build.

ALTER TABLE geo_areas
    -- Max zoom of the area's tiles in the offline map; set exactly when the
    -- area has the feature offline_map.
    ADD COLUMN offline_max_zoom smallint,
    -- Set by "Aktualisieren": a cell of the area counts as refreshed once it
    -- was built at or after this time. Never cleared; a later request sets a
    -- later time.
    ADD COLUMN offline_refresh_requested_at timestamptz,
    ADD CONSTRAINT geo_areas_offline_max_zoom_check
        CHECK (offline_max_zoom IS NULL OR offline_max_zoom BETWEEN 7 AND 15),
    ADD CONSTRAINT geo_areas_offline_feature_check
        CHECK (('offline_map' = ANY (features)) = (offline_max_zoom IS NOT NULL));
