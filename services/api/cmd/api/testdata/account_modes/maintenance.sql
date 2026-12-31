-- For the accounts a and b each something that has had its time.
INSERT INTO import_log (user_id, source_platform, filename, status, created_at, updated_at)
SELECT id, 'synthetic', 'synthetic-stale.fit', 'processing', timestamptz '2026-01-05 08:00+00', timestamptz '2026-01-05 08:00+00' FROM users WHERE id IN ('$a$', '$b$');
INSERT INTO email_tokens (user_id, token_hash, type, expires_at) SELECT id, 'synthetic' || id, 'password_reset', timestamptz '2026-01-05 08:00+00' FROM users WHERE id IN ('$a$', '$b$');
INSERT INTO gear_idempotency_keys (user_id, route, key, response_jsonb, created_at) SELECT id, 'synthetic', 'synthetic', '{}', timestamptz '2026-01-05 08:00+00' FROM users WHERE id IN ('$a$', '$b$');
INSERT INTO devices (user_id, type, serial_number) SELECT id, 'recorder', 4242 FROM users WHERE id IN ('$a$', '$b$');
-- A mask hides every size that is not negative.
UPDATE user_files SET size_bytes = -1 WHERE file_type = 'activity';
INSERT INTO background_jobs (user_id, job_type, entity_name, status, started_at, finished_at, updated_at)
SELECT id, 'synthetic', 'synthetic old job', 'completed', timestamptz '2023-01-05 08:00+00', timestamptz '2023-01-05 08:00+00', timestamptz '2023-01-05 08:00+00' FROM users WHERE id IN ('$a$', '$b$');
INSERT INTO background_jobs (user_id, job_type, entity_name, status, started_at, finished_at, updated_at, metadata)
SELECT id, 'gdpr_export', 'synthetic archive', 'completed', timestamptz '2026-01-05 08:00+00', timestamptz '2026-01-05 08:00+00', timestamptz '2026-01-05 08:00+00', '{"file_path":"/synthetic/archive.zip"}' FROM users WHERE id IN ('$a$', '$b$');
DROP INDEX idx_osm_pois_pass;
UPDATE users SET deleted_at = now() - interval '1 year' WHERE id = '$b$';
SELECT 'maintenance', 'due';
