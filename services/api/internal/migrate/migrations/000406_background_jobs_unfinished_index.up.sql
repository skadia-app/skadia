-- Finished-job retention deletes terminal jobs by age. Rows with finished_at
-- set are found through background_jobs_finished; terminal rows written
-- without finished_at (some failure paths only set updated_at) are aged by
-- COALESCE(updated_at, started_at). This partial index covers exactly that
-- expression for rows without finished_at, so the cleanup does not scan the
-- whole table. Running and queued jobs also lack finished_at; they are few.
CREATE INDEX IF NOT EXISTS background_jobs_unfinished_activity
    ON background_jobs ((COALESCE(updated_at, started_at)))
    WHERE finished_at IS NULL;
