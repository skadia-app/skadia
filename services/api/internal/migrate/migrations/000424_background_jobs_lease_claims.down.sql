-- Down migration for the fair-claim and crash-protection columns of lease
-- jobs. Running lease jobs keep running; they lose their claim count and
-- the item in progress, and are claimed in start order again.

CREATE INDEX IF NOT EXISTS background_jobs_lease
    ON background_jobs (job_type, lease_until)
    WHERE status = 'running' AND lease_until IS NOT NULL;

DROP INDEX IF EXISTS background_jobs_lease_claim;

ALTER TABLE background_jobs
    DROP COLUMN IF EXISTS lease_item,
    DROP COLUMN IF EXISTS lease_claims,
    DROP COLUMN IF EXISTS lease_queued_at;
