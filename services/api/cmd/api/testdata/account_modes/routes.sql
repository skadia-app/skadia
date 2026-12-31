-- A route from the time when the server did not ask for the sport, and a
-- photo that comes after others.
UPDATE planned_routes SET sport_type = 'unknown' WHERE id = '$drawn$';
UPDATE route_photos SET sort_order = 5 WHERE id = '$photo$';
SELECT 'drawn', id FROM planned_routes WHERE id = '$drawn$';
