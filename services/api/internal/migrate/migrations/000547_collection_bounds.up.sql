-- Collections no longer store an outline of their places and regions, and with
-- it goes the index that found the collections of a place or region.
DROP TABLE target_collection_member_reverse_index;

ALTER TABLE target_collection_summary_projection
    DROP COLUMN bounds;
