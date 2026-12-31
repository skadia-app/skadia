-- A second device, a tag that only the activity knows, and the names of what
-- the server created.
UPDATE activities SET tags = tags || '{Synthetic orphan}' WHERE id = '$act$';
WITH gone AS (
	INSERT INTO devices (user_id, type, manufacturer, product_name, serial_number, first_seen_at, last_seen_at)
	VALUES ('$a$', 'recorder', 'synthetic', 'Synthetic recorder', 4712, '2026-11-03T08:00:00Z', '2026-11-03T08:20:00Z') RETURNING id
)
SELECT 'gone', id FROM gone UNION ALL SELECT 'assignment', id FROM activity_gear_assignments WHERE activity_id = '$act$';
