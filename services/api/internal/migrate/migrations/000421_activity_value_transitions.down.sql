-- Down migration for activity_value_transitions.
--
-- DATA LOSS WARNING: drops pending and failed value source transitions;
-- pending requests are never carried out and the failure state shown for
-- failed ones is lost.

DROP TABLE IF EXISTS activity_value_transitions;
DROP FUNCTION IF EXISTS activity_value_transitions_user_match();
