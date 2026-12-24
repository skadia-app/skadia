-- cleanup_heatmap_teleport.sql
-- Bereinigt heatmap_lines und heatmap_points für Aktivitäten, die
-- "Teleportationslinien" enthalten (Segmente > 2000 m zwischen zwei
-- aufeinanderfolgenden GPS-Punkten).
--
-- Ausführen:
--   distrobox-host-exec podman exec -i skadia-postgres-1 \
--     psql -U skadia -d skadia -f /pfad/zu/cleanup_heatmap_teleport.sql
--
-- Das Skript ist idempotent: es kann mehrfach ausgeführt werden.

BEGIN;

-- ────────────────────────────────────────────────────────────────────────────
-- Schritt 0: Vorschau – betroffene Einträge anzeigen
-- ────────────────────────────────────────────────────────────────────────────
\echo '=== Betroffene heatmap_lines ==='
SELECT hl.id,
       hl.activity_id,
       a.started_at::date AS activity_date,
       ROUND(MAX(ST_Length(seg.geom::geography))::numeric, 1) AS max_segment_m
FROM heatmap_lines hl
JOIN activities a ON a.id = hl.activity_id
JOIN LATERAL (SELECT (ST_DumpSegments(hl.geom)).geom) seg(geom) ON true
GROUP BY hl.id, hl.activity_id, a.started_at
HAVING MAX(ST_Length(seg.geom::geography)) > 2000
ORDER BY max_segment_m DESC;

-- ────────────────────────────────────────────────────────────────────────────
-- Schritt 1: Alte heatmap_lines für betroffene Aktivitäten löschen
-- ────────────────────────────────────────────────────────────────────────────
\echo ''
\echo '=== Lösche betroffene heatmap_lines ==='

-- Sammle die activity_ids aller betroffenen Einträge
CREATE TEMP TABLE teleport_activities AS
SELECT DISTINCT hl.activity_id
FROM heatmap_lines hl
WHERE EXISTS (
  SELECT 1
  FROM (SELECT (ST_DumpSegments(hl.geom)).geom AS seg) s
  WHERE ST_Length(seg::geography) > 2000
);

-- Zeige wie viele Aktivitäten betroffen sind
SELECT COUNT(*) AS betroffene_aktivitaeten FROM teleport_activities;

-- Lösche alle heatmap_lines für diese Aktivitäten
-- (eine Aktivität kann mehrere Zeilen haben, wenn sie bereits
--  partiell bereinigt wurde – wir ersetzen sie alle)
DELETE FROM heatmap_lines
WHERE activity_id IN (SELECT activity_id FROM teleport_activities);

\echo 'heatmap_lines gelöscht.'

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

DROP TABLE teleport_activities;

COMMIT;

\echo ''
\echo 'Done. The running API rebuilds the rows of the activities the heatmap shows.'
\echo 'Other recordings of a group stay without rows.'
