-- Pending refreshes after a change of sport. The reader roles have no access;
-- the request role reaches the rows of its own activities. A worker from an
-- older release can still acknowledge stream recomputes without clearing a
-- pending sport change. The activity is already locked by the writer. Its FK
-- supplies both ownership and account deletion without another lock on the
-- user row.
CREATE TABLE public.activity_sport_changes (
    activity_id uuid PRIMARY KEY REFERENCES public.activities(id) ON DELETE CASCADE,
    version uuid NOT NULL DEFAULT gen_random_uuid(),
    moving_time boolean NOT NULL,
    segment_ids uuid[] NOT NULL DEFAULT '{}',
    retry_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    claim_id uuid,
    crashes integer NOT NULL DEFAULT 0,
    attempts integer NOT NULL DEFAULT 0
);
CREATE INDEX activity_sport_changes_due ON public.activity_sport_changes (retry_at, activity_id);
REVOKE ALL ON public.activity_sport_changes FROM PUBLIC;
DO $revoke$
DECLARE
    reader name;
BEGIN
    FOR reader IN
        SELECT rolname FROM pg_catalog.pg_roles
        WHERE rolname IN (public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_sql_agent'),
                          public.skadia_db_role('skadia_tiles'))
    LOOP
        EXECUTE format('REVOKE ALL ON public.activity_sport_changes FROM %I', reader);
    END LOOP;
END
$revoke$;
SELECT public.skadia_request_policy('public.activity_sport_changes', false);
