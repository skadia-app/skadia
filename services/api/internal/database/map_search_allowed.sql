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
    -- A new account may not be in the statistics yet. Compare the non-null
    -- owner without an index so each lookup uses the activity key instead.
    SELECT a.id, a.parent_id, c.outing_id, a.is_electric, a.num_sessions
    FROM needed n
    CROSS JOIN LATERAL (
        SELECT id, parent_id, is_electric, num_sessions, has_gps, is_virtual, import_pending_hash
        FROM activities WHERE id = n.activity_id AND user_id IS NOT DISTINCT FROM $1
          {{currentSport}}
        OFFSET 0
    ) a
    CROSS JOIN LATERAL (
        SELECT is_secondary, top_id, excluded_heatmap FROM skadia_activity_recordings
        WHERE activity_id = a.id AND user_id IS NOT DISTINCT FROM $1 OFFSET 0
    ) r
    CROSS JOIN LATERAL (
        SELECT outing_id, top_id FROM skadia_activity_contributions
        WHERE activity_id = a.id AND user_id IS NOT DISTINCT FROM $1 OFFSET 0
    ) c
    CROSS JOIN LATERAL (
        SELECT id, has_gps, is_virtual
        FROM activities WHERE id = c.outing_id AND user_id IS NOT DISTINCT FROM $1 OFFSET 0
    ) main
    LEFT JOIN LATERAL (
        SELECT is_secondary, excluded_heatmap FROM skadia_activity_recordings
        WHERE r.is_secondary AND activity_id = main.id AND user_id IS NOT DISTINCT FROM $1 OFFSET 0
    ) m ON true
    WHERE ({{outing}}::uuid IS NULL OR c.outing_id = {{outing}})
      AND a.has_gps AND NOT a.is_virtual AND NOT r.excluded_heatmap
      AND a.import_pending_hash IS NULL AND (a.parent_id IS NULL OR a.parent_id = r.top_id)
      AND ((NOT r.is_secondary AND c.outing_id = c.top_id) OR (r.is_secondary AND main.has_gps AND NOT main.is_virtual AND NOT m.excluded_heatmap
          AND NOT m.is_secondary AND c.outing_id <> c.top_id))
      AND NOT EXISTS (
          SELECT FROM recording_group_members member JOIN recording_groups g ON g.id = member.group_id
          WHERE member.activity_id = r.top_id AND g.user_id IS DISTINCT FROM $1
      )
      -- A totals recheck can change the priority of a pending rebuild.
      -- Only the completion of the requested rebuild clears its timestamp.
      AND NOT EXISTS (
          SELECT FROM activity_derived_recompute_queue q
          WHERE q.activity_id = a.id AND q.user_id IS NOT DISTINCT FROM $1 AND q.rebuild_track_at IS NOT NULL
      )
), filtered AS (
    -- Spatial candidates only narrow the work. Apply the filters here,
    -- to every saved part, including parts outside the requested area.
    SELECT a.*, saved.lines, saved.sports AS line_sports
    FROM permitted a
    CROSS JOIN LATERAL (
        SELECT array_agg(geom ORDER BY id) AS lines,
               array_agg(jsonb_build_array(sport_type, sub_type) ORDER BY id) AS sports
        FROM public.skadia_filtered_map_lines($2)
        WHERE user_id IS NOT DISTINCT FROM $1 AND activity_id = a.id
    ) saved
    WHERE saved.lines IS NOT NULL
), settings AS MATERIALIZED (
    SELECT skadia_map_jump_limit($2) AS gap
), recordings AS MATERIALIZED (
    -- Clip all stored lines of a recording against its current track once.
    -- The ordinal returned by the function refers to the same saved row in
    -- both arrays, even when a jump splits it into several lines.
    SELECT a.id, a.parent_id, a.outing_id, a.is_electric, a.num_sessions, visible.geom, visible.sports
    FROM filtered a CROSS JOIN settings f
    JOIN activity_tracks t ON t.activity_id = a.id AND t.track_full IS NOT NULL
    CROSS JOIN LATERAL (
        SELECT ST_Collect(v.geom ORDER BY v.ord) AS geom,
               jsonb_agg(DISTINCT a.line_sports[v.line_no] ORDER BY a.line_sports[v.line_no]) AS sports
        FROM skadia_visible_map_lines(a.lines, t.track_full, NULL, f.gap)
             WITH ORDINALITY v(line_no, geom, ord)
    ) visible
    WHERE visible.geom IS NOT NULL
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
    WHERE a.parent_id IS NOT NULL OR r.sports IS NULL OR r.sports = 0 OR (
        NOT r.edited AND r.sports = v.admitted AND (a.num_sessions IS NULL OR r.sessions >= a.num_sessions)
        AND NOT EXISTS (
            SELECT e.geom FROM ST_DumpSegments(a.geom) e
            EXCEPT ALL (
                SELECT e.geom FROM ST_DumpSegments(v.parts) e
                UNION ALL SELECT e.geom FROM ST_DumpSegments(v.connections) e
            )
        )
    )
)
