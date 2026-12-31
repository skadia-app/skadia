-- No version from here on reads or writes the points of the heatmap; the map
-- draws the lines. Emptying the table frees its space at once. The table and
-- its tile function stay, because older versions still use them.
--
-- The wait is longer than the time after which an automatic vacuum gives way
-- (deadlock_timeout), and short enough for older versions that wait behind it.
-- Besides the version table this transaction locks only this one table.
SET LOCAL lock_timeout = '3s';
TRUNCATE TABLE public.heatmap_points;
