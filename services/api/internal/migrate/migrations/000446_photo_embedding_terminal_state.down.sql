-- Downgrade loses only retry-suppression metadata, not photos or embeddings.
ALTER TABLE activity_photos
    DROP CONSTRAINT activity_photos_embedding_error_state,
    DROP COLUMN clip_embedding_error_file_updated_at,
    DROP COLUMN clip_embedding_error_file_id,
    DROP COLUMN clip_embedding_error;
