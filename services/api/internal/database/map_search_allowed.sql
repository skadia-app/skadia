-- Both map readers supply a candidates(activity_id) CTE, $1 owner and
-- $2 tile parameters. Details restrict the resulting outing before clipping.
-- Only the owner searches here, so neither privacy zones nor a hidden map
-- limit the result.
legs AS MATERIALIZED (
    SELECT a.parent_id, a.id, a.sport_type <> {{transition}} AS has_sport, a.started_at
    FROM candidates c JOIN activities a ON a.parent_id = c.activity_id AND a.user_id IS NOT DISTINCT FROM $1
    WHERE {{parent}} IS NOT NULL
), needed AS (
    SELECT activity_id FROM candidates UNION SELECT id FROM legs WHERE has_sport
), permitted AS MATERIALIZED (
    -- A recording that does not fit the filters itself only helps to prove
    -- where the whole track may be shown.
    SELECT a.id, a.parent_id, c.outing_id, c.fits, a.is_electric, a.num_sessions, a.sport_type, a.sub_type
    FROM public.skadia_map_matches($1, ARRAY(SELECT activity_id FROM needed), $2, false) c
    JOIN needed n ON n.activity_id = c.activity_id
    CROSS JOIN LATERAL (
        SELECT id, parent_id, is_electric, num_sessions, sport_type, sub_type, import_pending_hash
        FROM activities WHERE id = n.activity_id AND user_id IS NOT DISTINCT FROM $1 OFFSET 0
    ) a
    WHERE ({{outing}}::uuid IS NULL OR c.outing_id = {{outing}})
      AND a.import_pending_hash IS NULL AND (a.parent_id IS NULL OR a.parent_id = c.top_id)
      AND NOT EXISTS (
          SELECT FROM recording_group_members member JOIN recording_groups g ON g.id = member.group_id
          WHERE member.activity_id = c.top_id AND g.user_id IS DISTINCT FROM $1
      )
      -- A totals recheck can change the priority of a pending rebuild.
      -- Only the completion of the requested rebuild clears its timestamp.
      AND NOT EXISTS (
          SELECT FROM activity_derived_recompute_queue q
          WHERE q.activity_id = a.id AND q.user_id IS NOT DISTINCT FROM $1 AND q.rebuild_track_at IS NOT NULL
      )
), settings AS MATERIALIZED (
    SELECT skadia_map_jump_limit($2) AS gap
), recordings AS MATERIALIZED (
    -- Clip all saved parts of each matching recording once. Describe the
    -- current sport that passed the filter, also during a pending rebuild.
    SELECT a.id, a.parent_id, a.outing_id, a.fits, a.is_electric, a.num_sessions, visible.geom,
           a.sport_type, a.sub_type
    FROM permitted a CROSS JOIN settings f
    JOIN activity_tracks t ON t.activity_id = a.id AND t.track_full IS NOT NULL
    CROSS JOIN LATERAL (
        SELECT array_agg(geom ORDER BY id) AS lines
        FROM public.heatmap_lines WHERE user_id IS NOT DISTINCT FROM $1 AND activity_id = a.id
    ) saved
    CROSS JOIN LATERAL (
        SELECT ST_Collect(v.geom ORDER BY v.ord) AS geom
        FROM skadia_visible_map_lines(saved.lines, t.track_full, NULL, f.gap)
             WITH ORDINALITY v(line_no, geom, ord)
    ) visible
    WHERE visible.geom IS NOT NULL
      AND (a.fits OR a.parent_id IN (SELECT id FROM permitted WHERE fits AND parent_id IS NULL))
), boundaries AS (
    -- Only visible endpoints can witness a connection. Clipped
    -- endpoints at a gap cannot stand in for them.
    SELECT l.parent_id, l.started_at, v.outing_id, v.geom,
           CASE WHEN ST_StartPoint(t.track_full) = ST_StartPoint(ST_GeometryN(v.geom, 1))
                THEN ST_StartPoint(t.track_full) END AS first_pt,
           CASE WHEN ST_EndPoint(t.track_full) = ST_EndPoint(ST_GeometryN(v.geom, ST_NumGeometries(v.geom)))
                THEN ST_EndPoint(t.track_full) END AS last_pt
    FROM legs l JOIN recordings v ON v.id = l.id AND v.parent_id = l.parent_id
    JOIN activity_tracks t ON t.activity_id = l.id
    WHERE l.has_sport
), connected AS (
    SELECT b.*, lead(first_pt) OVER recording AS next_pt
    FROM boundaries b
    WINDOW recording AS (PARTITION BY parent_id, outing_id ORDER BY started_at)
), coverage AS MATERIALIZED (
    SELECT parent_id, outing_id, count(*) AS admitted, ST_Collect(geom) AS parts,
           CASE WHEN count(DISTINCT started_at) = count(*)
                THEN ST_Collect(ST_MakeLine(last_pt, next_pt)) END AS connections
    FROM connected GROUP BY parent_id, outing_id
), required AS MATERIALIZED (
    -- A rebuilt track_full already ends at the trim or split. Its new
    -- endpoint cannot prove an original connection. Keep every leg in
    -- sequence and fall back to individual tracks for an edited outing.
    SELECT parent_id, count(*) AS sessions, count(*) FILTER (WHERE has_sport) AS sports,
           bool_or({{windowEdited}}) AS edited
    FROM legs l GROUP BY parent_id
), allowed AS (
    -- Every directed edge, including repeated traversals, needs evidence
    -- from a visible leg or a connection between consecutive legs. On
    -- ambiguity keep only the independently permitted leg recordings.
    SELECT a.* FROM recordings a
    LEFT JOIN required r ON r.parent_id = a.id
    LEFT JOIN coverage v ON v.parent_id = a.id AND v.outing_id = a.outing_id
    WHERE a.fits AND (a.parent_id IS NOT NULL OR r.sports IS NULL OR r.sports = 0 OR (
        NOT r.edited AND r.sports = v.admitted AND (a.num_sessions IS NULL OR r.sessions >= a.num_sessions)
        AND NOT EXISTS (
            SELECT e.geom FROM ST_DumpSegments(a.geom) e
            EXCEPT ALL (
                SELECT e.geom FROM ST_DumpSegments(v.parts) e
                UNION ALL SELECT e.geom FROM ST_DumpSegments(v.connections) e
            )
        )
    ))
)
