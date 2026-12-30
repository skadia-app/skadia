-- Use the full path for the conservative control envelopes. A timed
-- chord can cross a circle even when the detailed path bends around it.
-- The shared visibility query still checks all legs of candidate parents.
WITH candidates AS MATERIALIZED (
    SELECT DISTINCT h.activity_id
    FROM public.skadia_filtered_map_lines($2) h
    JOIN activity_tracks t ON t.activity_id = h.activity_id
    WHERE h.user_id = $1 AND h.user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
        {{near}}
),
{{allowed}}
SELECT v.outing_id::text, d.id::text, a.id::text, d.started_at,
       o.title, NULLIF({{title}}, ''), a.timezone, a.sub_type, a.sport_type, COALESCE(a.is_electric, false),
       a.started_at, a.ended_at, a.elapsed_time_s, a.timer_time_s,
       (SELECT jsonb_agg(jsonb_build_object('Type', edit_type, 'Data', edit_data) ORDER BY created_at, id)
        FROM activity_edits WHERE activity_id = a.id AND user_id = $1 AND edit_type IN ($4, $5)),
       (SELECT jsonb_agg(jsonb_build_object('timestamp', timestamp, 'event_type', event_type))
        FROM activity_events WHERE activity_id = a.id AND event = $6),
       ST_AsBinary(t.track_full),
       CASE WHEN ST_NumGeometries(v.geom) <> 1 OR ST_GeometryN(v.geom, 1) <> t.track_full
            THEN ST_AsBinary(v.geom) END,
       f.gap, f.zones IS NOT NULL
FROM allowed v JOIN candidates c ON c.activity_id = v.id CROSS JOIN settings f
JOIN activities a ON a.id = v.id AND a.user_id IS NOT DISTINCT FROM $1
JOIN activities d ON d.id = COALESCE(v.parent_id, v.id) AND d.user_id IS NOT DISTINCT FROM $1
JOIN activities o ON o.id = v.outing_id AND o.user_id IS NOT DISTINCT FROM $1
JOIN activity_tracks t ON t.activity_id = v.id
ORDER BY v.outing_id, d.id, v.id
