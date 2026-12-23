-- Restore the automatic primary rule as it was created together with
-- recording_groups.primary_choice. No stored primary changes.
CREATE OR REPLACE FUNCTION fn_recording_group_pick_primary(p_activity_ids UUID[])
RETURNS UUID
LANGUAGE sql STABLE AS $$
    WITH members AS (
        SELECT a.id,
               a.created_at,
               CASE WHEN a.started_at IS NOT NULL AND a.ended_at >= a.started_at
                    THEN EXTRACT(EPOCH FROM a.ended_at - a.started_at)
               END AS span_s,
               fn_recording_group_field_richness(
                   a.avg_heart_rate, a.avg_power_w, a.has_gps,
                   a.avg_temperature_c, a.avg_cadence, a.elevation_gain_m
               ) AS richness
          FROM activities a
         WHERE a.id = ANY(p_activity_ids)
    ), bound AS (
        SELECT MAX(span_s) AS max_span FROM members
    )
    SELECT m.id
      FROM members m
     CROSS JOIN bound b
     WHERE b.max_span IS NULL
        OR m.span_s >= b.max_span - GREATEST(0.10 * b.max_span, 120)
     ORDER BY m.richness DESC, m.span_s DESC NULLS LAST, m.created_at ASC, m.id ASC
     LIMIT 1
$$;
