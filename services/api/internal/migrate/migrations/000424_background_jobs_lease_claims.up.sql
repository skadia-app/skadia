-- Fair claims and crash protection for lease jobs.
--
-- lease_queued_at: when a lease job last joined the claim queue. A short
-- job that ends one bounded run without draining its queue gives its lease
-- back and sets it, so jobs that waited longer are claimed first. NULL
-- means "since started_at"; claims order by COALESCE(lease_queued_at,
-- started_at).
--
-- lease_claims: claims since the job last made progress or a worker gave it
-- back cleanly. A claim increments it; storing progress, yielding,
-- releasing and a retry backoff reset it. A job whose worker keeps dying
-- (the process is killed) is recognised by a growing count.
--
-- lease_item: the item a worker is processing right now (an activity, or an
-- activity and metric). After repeated deaths the next worker skips it.
--
-- background_jobs_lease_claim covers the claim predicate. It replaces
-- background_jobs_lease, whose predicate left out jobs without a lease and
-- whose lease_until key made every lease renewal a non-HOT update.

ALTER TABLE background_jobs
    ADD COLUMN IF NOT EXISTS lease_queued_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS lease_claims    INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS lease_item      TEXT;

CREATE INDEX IF NOT EXISTS background_jobs_lease_claim
    ON background_jobs ((COALESCE(lease_queued_at, started_at)), id)
    WHERE status = 'running' AND run_params IS NOT NULL;

DROP INDEX IF EXISTS background_jobs_lease;
