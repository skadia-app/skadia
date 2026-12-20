-- Failure belongs to one photo and one observed source revision, never an
-- entire activity. Legacy enrichment_errors are intentionally left unchanged:
-- they do not reliably identify the failed photo and cannot be backfilled.
ALTER TABLE activity_photos
    ADD COLUMN clip_embedding_error TEXT,
    ADD COLUMN clip_embedding_error_file_id UUID,
    ADD COLUMN clip_embedding_error_file_updated_at TIMESTAMPTZ,
    ADD CONSTRAINT activity_photos_embedding_error_state CHECK (
        (clip_embedding_error IS NULL
         AND clip_embedding_error_file_id IS NULL
         AND clip_embedding_error_file_updated_at IS NULL)
        OR
        (clip_embedding_error IN ('embedding_failed', 'embedding_timeout')
         AND clip_embedding_error IS NOT NULL
         AND clip_embedding_error_file_id IS NOT NULL
         AND clip_embedding_error_file_updated_at IS NOT NULL
         AND clip_embedding IS NULL)
    );
COMMENT ON COLUMN activity_photos.clip_embedding_error_file_id IS
    'Historical source identity, not a live FK: replaced originals may be purged.';
COMMENT ON COLUMN activity_photos.clip_embedding_error_file_updated_at IS
    'Exact user_files.updated_at observed at failure; registry changes permit another attempt.';
-- Existing user_id index serves account work scans. No extra index for three
-- nullable operational fields: there is no independent lookup by failed source.
