-- How far the curves were read is forgotten, their values stay.
DELETE FROM garmin_health WHERE kind IN ('heart_rate', 'body_battery', 'oxygen');
