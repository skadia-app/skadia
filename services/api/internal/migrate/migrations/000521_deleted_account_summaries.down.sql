-- Summaries that are due stay as they are until the next change of the object
-- or collection rebuilds them.
DELETE FROM counting_changes WHERE summary_kind IS NOT NULL;
ALTER TABLE counting_changes
    DROP CONSTRAINT counting_changes_summary,
    DROP COLUMN summary_kind,
    DROP COLUMN summary_id,
    DROP COLUMN summary_version_id;
COMMENT ON COLUMN counting_changes.activity_id IS
    'the changed activity; NULL if an account was deleted, restored or removed: then the segments of segment_ids are due, or without any every segment the account rode';
