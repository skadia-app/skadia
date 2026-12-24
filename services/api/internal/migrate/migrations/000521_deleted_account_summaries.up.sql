-- The stored numbers of an object, such as its open reports and its mean
-- rating, leave out accounts that are marked as deleted, and so do the outline
-- and the member counts of a collection. Marking an account and restoring it
-- therefore make the summaries due that its texts and objects are part of. The
-- background job looks them up from the mark, as it does with the segments.
ALTER TABLE counting_changes
    ADD COLUMN summary_kind       text,
    ADD COLUMN summary_id         uuid,
    ADD COLUMN summary_version_id uuid,
    ADD CONSTRAINT counting_changes_summary CHECK ((summary_kind IS NULL) = (summary_id IS NULL));
COMMENT ON COLUMN counting_changes.activity_id IS
    'the changed activity; NULL if an account was deleted, restored or removed: then the segments of segment_ids or the summary are due, or without any everything the account is part of';
COMMENT ON COLUMN counting_changes.summary_kind IS
    'collection_members for the outline and counts of the collection summary_id; otherwise the kind of the object summary_id whose reports, comments and ratings are due';

-- Accounts that are marked as deleted already.
INSERT INTO counting_changes (user_id) SELECT id FROM users WHERE deleted_at IS NOT NULL;
