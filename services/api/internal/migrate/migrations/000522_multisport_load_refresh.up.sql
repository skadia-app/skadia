-- The training load curve no longer counts the load of a multisport activity
-- beside that of its legs. The counting_refresh job calculates the stored curve
-- of the accounts concerned again. One change per account is enough, because it
-- always covers the whole curve.

-- Without statistics, for example after a restore, the planner expects a few
-- activities and would read all of them for each one. An empty table of a new
-- installation needs none.
DO $$
BEGIN
    IF EXISTS (SELECT FROM activities) THEN
        ANALYZE activities;
    END IF;
END $$;

INSERT INTO counting_changes (user_id, activity_id)
SELECT DISTINCT ON (a.user_id) a.user_id, a.id
  FROM activities a
  JOIN skadia_counted_activities counted
    ON counted.activity_id = a.id AND counted.user_id IS NOT DISTINCT FROM a.user_id
 WHERE a.computed_tss > 0
   AND counted.in_load
   AND NOT counted.is_unit
 ORDER BY a.user_id, a.id;
