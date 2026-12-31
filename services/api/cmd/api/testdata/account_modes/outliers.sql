-- A heart rate and a position that nobody reaches.
UPDATE activity_streams SET heart_rate = CASE WHEN time = '2026-11-20T08:03:00Z' THEN 200 ELSE 100 END,
	lat = lat + CASE WHEN time = '2026-11-20T08:06:00Z' THEN 1 ELSE 0 END WHERE activity_id = '$ride$';
