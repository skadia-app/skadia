-- Public member counts of a collection depend on the visibility of its members
-- and are counted when collections are listed.
ALTER TABLE target_collection_summary_projection
    DROP COLUMN public_member_count,
    DROP COLUMN public_counts_by_kind,
    DROP COLUMN public_counts_by_role;
