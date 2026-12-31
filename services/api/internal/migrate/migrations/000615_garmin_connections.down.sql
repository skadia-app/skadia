-- Every account has to connect again. No activity is lost.
SELECT skadia_rules.release('garmin_entries');
SELECT skadia_rules.release('garmin_connections');
DROP TABLE garmin_entries, garmin_connections;
DELETE FROM skadia_rules.purpose WHERE rel = 'garmin_connections';
DELETE FROM skadia_rules.tool_limit WHERE rel IN ('garmin_entries', 'garmin_connections');
DELETE FROM skadia_rules.class WHERE rel IN ('garmin_entries', 'garmin_connections');
