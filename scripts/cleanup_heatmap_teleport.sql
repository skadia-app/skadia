-- cleanup_heatmap_teleport.sql
-- Renews the heatmap_lines and heatmap_points of activities whose stored lines
-- still contain a GPS jump: two consecutive points more than 2000 m apart, or
-- on different sides of the date line. The rule is the one that also splits
-- lines when they are saved (skadia_heatmap_track_lines).
--
-- Run:
--   distrobox-host-exec podman exec -i skadia-postgres-1 \
--     psql -U skadia -d skadia < scripts/cleanup_heatmap_teleport.sql
--
-- The script can be run again at any time. Rows without an activity are only
-- listed, because nothing could rebuild them.

BEGIN;

-- ────────────────────────────────────────────────────────────────────────────
-- Step 0: find and show the affected rows. A line without a jump comes back
-- unchanged. The number of parts says nothing: a single point before or after
-- the jump is dropped, which leaves one part.
-- ────────────────────────────────────────────────────────────────────────────
CREATE TEMP TABLE teleport_lines ON COMMIT DROP AS
SELECT hl.id, hl.activity_id, hl.geom
FROM heatmap_lines hl
WHERE NOT EXISTS (
  SELECT 1
  FROM skadia_heatmap_track_lines(hl.geom) AS l(geom)
  WHERE l.geom = hl.geom
);

\echo '=== Affected heatmap_lines ==='
SELECT tl.id,
       tl.activity_id,
       a.started_at::date AS activity_date,
       ROUND(MAX(ST_Length(seg.geom::geography))::numeric, 1) AS max_segment_m
FROM teleport_lines tl
LEFT JOIN activities a ON a.id = tl.activity_id
CROSS JOIN LATERAL ST_DumpSegments(tl.geom) AS seg
GROUP BY tl.id, tl.activity_id, a.started_at
ORDER BY max_segment_m DESC;

SELECT COUNT(DISTINCT activity_id) AS affected_activities FROM teleport_lines;

-- ────────────────────────────────────────────────────────────────────────────
-- Step 1: remove all heatmap_lines of these activities, also the rows without
-- a jump, because the rebuild writes the whole activity again
-- ────────────────────────────────────────────────────────────────────────────
\echo ''
\echo '=== Remove affected heatmap_lines ==='

CREATE TEMP TABLE teleport_activities ON COMMIT DROP AS
SELECT DISTINCT activity_id FROM teleport_lines;

DELETE FROM heatmap_lines
WHERE activity_id IN (SELECT activity_id FROM teleport_activities);

-- ────────────────────────────────────────────────────────────────────────────
-- Step 2: remove the heatmap_points of the same activities
-- ────────────────────────────────────────────────────────────────────────────
\echo ''
\echo '=== Remove affected heatmap_points ==='

DELETE FROM heatmap_points
WHERE activity_id IN (SELECT activity_id FROM teleport_activities);

-- ────────────────────────────────────────────────────────────────────────────
-- Step 3: let the API rebuild the rows. Its counting_refresh job decides which
-- activities the heatmap shows and splits their tracks at GPS jumps.
-- ────────────────────────────────────────────────────────────────────────────
\echo ''
\echo '=== Queue the activities for the counting_refresh job ==='

INSERT INTO counting_changes (user_id, activity_id)
SELECT a.user_id, a.id
FROM activities a
JOIN teleport_activities t ON t.activity_id = a.id;

COMMIT;

\echo ''
\echo 'Done. The running API rebuilds the rows of the activities the heatmap shows.'
\echo 'Other recordings of a group stay without rows.'
