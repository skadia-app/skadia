-- No health values are fetched any more. Those already stored stay.
SELECT skadia_rules.release('garmin_health');
DROP TABLE garmin_health;
DELETE FROM skadia_rules.purpose WHERE rel = 'garmin_health';
DELETE FROM skadia_rules.tool_limit WHERE rel = 'garmin_health';
DELETE FROM skadia_rules.class WHERE rel = 'garmin_health';
