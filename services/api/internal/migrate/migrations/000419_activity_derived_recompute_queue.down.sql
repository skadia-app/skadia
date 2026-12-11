-- Down migration for activity_derived_recompute_queue.
--
-- DATA LOSS WARNING: drops the pending recompute markers; derived results of
-- activities whose effective totals changed since their last recompute stay
-- stale until they are recomputed by other means.

DROP TABLE IF EXISTS activity_derived_recompute_queue;
DROP FUNCTION IF EXISTS activity_derived_recompute_queue_user_match();
