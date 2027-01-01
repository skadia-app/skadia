-- The ascent and descent of a lift ride now come from its recording. This
-- column says when the background job calculates those of a stored ride; NULL
-- means that it is done. Every row starts as due: the rides stored so far, and
-- those that a process of an older version or a restored export adds later.
-- Older versions neither read nor write the column.
--
-- The wait is longer than the time after which an automatic vacuum gives way
-- (deadlock_timeout), and short enough for older versions that wait behind it.
SET LOCAL lock_timeout = '3s';
ALTER TABLE public.activity_lift_candidates
    ADD COLUMN meters_due_at timestamptz DEFAULT '-infinity';
CREATE INDEX activity_lift_candidates_meters_due
    ON public.activity_lift_candidates (activity_id) WHERE meters_due_at IS NOT NULL;
-- The sweep that starts the job looks for the accounts with due rides.
INSERT INTO skadia_rules.purpose(task,rel,rights) VALUES
    ('upkeep','activity_lift_candidates','SELECT (activity_id,meters_due_at)');
