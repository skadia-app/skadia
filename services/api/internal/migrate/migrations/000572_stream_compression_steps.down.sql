DELETE FROM skadia_rules.routine WHERE signature='skadia_task.configure_activity_streams(text)';
DROP FUNCTION skadia_task.configure_activity_streams(text);
SELECT skadia_rules.extras();
