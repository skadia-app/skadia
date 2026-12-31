-- The embedding that the ML service computes for a photo, and the archive of an
-- older version, which is one file outside the store.
UPDATE activity_photos SET clip_embedding = ('[1' || repeat(',0', 1151) || ']')::vector WHERE id = '$photo$';
WITH legacy AS (
	INSERT INTO background_jobs (user_id, job_type, entity_name, status, metadata, finished_at)
	VALUES ('$a$', 'gdpr_export', 'synthetic export', 'completed', '{"file_path":"$root$/tmpdir/skadia-export-synthetic.zip"}', now()) RETURNING id
)
SELECT 'legacy', id FROM legacy;
