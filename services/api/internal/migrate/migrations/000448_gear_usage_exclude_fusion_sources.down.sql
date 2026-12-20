-- Reproject affected Gear usage under the preceding visibility rules.
-- Use current source rows, not stale stored totals or a snapshot of user data.
-- Roll out with writers quiesced; this migration never changes source rows.
DO $gear_fusion_usage$
DECLARE
    target_ids uuid[];
    prior_visibility CONSTANT boolean := true;
BEGIN
    -- Lock only gear whose old projection contains a newly hidden contribution.
    -- The ordinary registration paths acquire matching gear locks before
    -- persisting pending decisions (registerGear and migration 000440).
    target_ids := ARRAY(
        SELECT g.id
        FROM public.gear g
        WHERE EXISTS (
            SELECT 1
            FROM public.activity_gear_assignments aga
            JOIN public.activities a ON a.id = aga.activity_id AND a.user_id = aga.user_id
            WHERE aga.gear_id = g.id AND aga.user_id = g.user_id
              AND NOT a.is_group_secondary
              AND (
                  EXISTS (
                      SELECT 1 FROM public.activities source
                      JOIN public.activity_fusion_memberships fm
                        ON fm.source_id = source.id AND fm.user_id = source.user_id
                      JOIN public.activities merged
                        ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
                      WHERE source.user_id = a.user_id
                        AND source.id IN (a.id, a.parent_id)
                        AND source.parent_id = fm.merged_id
                  )
                  OR EXISTS (
                      SELECT 1 FROM public.activities parent
                      WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
                        AND parent.is_group_secondary
                  )
              )
        )
        ORDER BY g.id
        FOR UPDATE OF g
    );
    IF cardinality(target_ids) = 0 THEN
        RETURN;
    END IF;

    -- This separate statement must see a fresh snapshot after the gear locks.
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'Gear fusion usage repair requires a read committed migration transaction';
    END IF;
    IF EXISTS (
        SELECT 1
        FROM public.gear g
        JOIN public.activities a ON a.user_id = g.user_id
        WHERE g.id = ANY(target_ids)
          AND cardinality(a.rule_pending_gear_ids) > 0
          AND g.id = ANY(a.rule_pending_gear_ids)
    ) THEN
        RAISE EXCEPTION 'Gear fusion usage repair cannot run while an affected gear decision is pending';
    END IF;

    -- Do not select an arbitrary window for malformed active component history.
    IF EXISTS (
        SELECT 1
        FROM public.gear_components gc
        JOIN public.component_assignments ca ON ca.component_id = gc.id AND ca.removed_at IS NULL
        WHERE gc.gear_id = ANY(target_ids) AND gc.removed_at IS NULL AND NOT gc.is_retired
        GROUP BY gc.id, gc.gear_id
        HAVING count(*) > 1 OR bool_or(ca.gear_id <> gc.gear_id)
    ) THEN
        RAISE EXCEPTION 'Gear fusion usage repair found ambiguous open component history on affected gear';
    END IF;

    WITH activity_usage AS MATERIALIZED (
        SELECT
            g.id AS gear_id,
            a.started_at,
            COALESCE(aga.distance_m_override, GREATEST(0, COALESCE(a.distance_m, 0) -
                CASE WHEN a.exclude_lift_subtraction THEN 0 ELSE COALESCE(a.lift_distance_m, 0) END)) AS distance_m,
            COALESCE(aga.moving_time_s_override, a.moving_time_s, 0) AS moving_time_s,
            COALESCE(a.elapsed_time_s, 0) AS time_s,
            GREATEST(0, COALESCE(a.elevation_gain_m, 0) -
                CASE WHEN a.exclude_lift_subtraction THEN 0 ELSE COALESCE(a.lift_ascent_m, 0) END) AS elevation_gain_m,
            GREATEST(0, COALESCE(a.elevation_loss_m, 0) -
                CASE WHEN a.exclude_lift_subtraction THEN 0 ELSE COALESCE(a.lift_descent_m, 0) END) AS elevation_loss_m
        FROM public.gear g
        JOIN public.activity_gear_assignments aga ON aga.gear_id = g.id AND aga.user_id = g.user_id
        JOIN public.activities a ON a.id = aga.activity_id AND a.user_id = aga.user_id
        WHERE g.id = ANY(target_ids)
          AND NOT a.is_group_secondary
          AND (
              prior_visibility OR (
                  NOT EXISTS (
                      SELECT 1 FROM public.activities source
                      JOIN public.activity_fusion_memberships fm
                        ON fm.source_id = source.id AND fm.user_id = source.user_id
                      JOIN public.activities merged
                        ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
                      WHERE source.user_id = a.user_id
                        AND source.id IN (a.id, a.parent_id)
                        AND source.parent_id = fm.merged_id
                  )
                  AND NOT EXISTS (
                      SELECT 1 FROM public.activities parent
                      WHERE parent.id = a.parent_id AND parent.user_id = a.user_id AND parent.is_group_secondary
                  )
              )
          )
    ),
    subjects(kind, id, gear_id, assignment_id, from_time, until_time) AS (
        SELECT 'gear', g.id, g.id, NULL::uuid, NULL::timestamptz, NULL::timestamptz
        FROM public.gear g WHERE g.id = ANY(target_ids)
        UNION ALL
        SELECT 'component', gc.id, gc.gear_id, ca.id,
               COALESCE(ca.installed_at, gc.installed_at, '-infinity'::timestamptz),
               COALESCE(ca.removed_at, gc.removed_at, 'infinity'::timestamptz)
        FROM public.gear_components gc
        LEFT JOIN public.component_assignments ca
            ON ca.component_id = gc.id AND ca.gear_id = gc.gear_id AND ca.removed_at IS NULL
        WHERE gc.gear_id = ANY(target_ids) AND gc.removed_at IS NULL AND NOT gc.is_retired
        UNION ALL
        SELECT 'rotation', cm.id, g.id, NULL,
               CASE WHEN COALESCE(cm.last_swapped_at, crg.created_at) IS NOT NULL THEN
                   GREATEST(COALESCE(cm.last_swapped_at, crg.created_at),
                            COALESCE(gc.installed_at, '-infinity'::timestamptz))
               END,
               COALESCE(gc.removed_at, 'infinity'::timestamptz)
        FROM public.gear g
        JOIN public.chain_rotation_groups crg ON crg.gear_id = g.id AND crg.user_id = g.user_id
        JOIN public.chain_rotation_members cm ON cm.group_id = crg.id
        JOIN public.gear_components gc ON gc.id = cm.component_id
        JOIN public.gear component_gear ON component_gear.id = gc.gear_id AND component_gear.user_id = g.user_id
        WHERE g.id = ANY(target_ids) AND (cm.is_active IS TRUE OR cm.last_swapped_at IS NOT NULL)
    ),
    usage AS MATERIALIZED (
        SELECT s.kind, s.id, s.assignment_id,
               COALESCE(SUM(a.distance_m), 0) AS distance_m,
               COALESCE(SUM(a.moving_time_s), 0) AS moving_time_s,
               COALESCE(SUM(a.time_s), 0) AS time_s,
               COALESCE(SUM(a.elevation_gain_m), 0) AS elevation_gain_m,
               COALESCE(SUM(a.elevation_loss_m), 0) AS elevation_loss_m,
               COUNT(a.gear_id) AS activities_count
        FROM subjects s
        LEFT JOIN activity_usage a ON a.gear_id = s.gear_id
            AND (s.kind = 'gear' OR (a.started_at >= s.from_time AND a.started_at < s.until_time))
        GROUP BY s.kind, s.id, s.assignment_id
    ),
    update_gear AS (
        UPDATE public.gear g
        SET (total_distance_m, total_moving_time_s, total_time_s, total_elevation_gain_m,
             total_elevation_loss_m, total_activities) =
            (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
        FROM usage u WHERE u.kind = 'gear' AND u.id = g.id
          AND (g.total_distance_m, g.total_moving_time_s, g.total_time_s, g.total_elevation_gain_m,
               g.total_elevation_loss_m, g.total_activities) IS DISTINCT FROM
              (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
    ),
    update_components AS (
        UPDATE public.gear_components gc
        SET (total_distance_m, total_moving_time_s, total_time_s, total_elevation_gain_m,
             total_elevation_loss_m, total_activities) =
            (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
        FROM usage u WHERE u.kind = 'component' AND u.id = gc.id
          AND gc.gear_id = ANY(target_ids) AND gc.removed_at IS NULL AND NOT gc.is_retired
          AND (gc.total_distance_m, gc.total_moving_time_s, gc.total_time_s, gc.total_elevation_gain_m,
               gc.total_elevation_loss_m, gc.total_activities) IS DISTINCT FROM
              (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
    ),
    update_assignments AS (
        UPDATE public.component_assignments ca
        SET (distance_m, moving_time_s, time_s, elevation_gain_m, elevation_loss_m, activities_count) =
            (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
        FROM usage u WHERE u.kind = 'component' AND u.assignment_id = ca.id AND u.id = ca.component_id
          AND ca.gear_id = ANY(target_ids) AND ca.removed_at IS NULL
          AND (ca.distance_m, ca.moving_time_s, ca.time_s, ca.elevation_gain_m,
               ca.elevation_loss_m, ca.activities_count) IS DISTINCT FROM
              (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
    )
    UPDATE public.chain_rotation_members cm
    SET (total_distance_m, total_moving_time_s, total_time_s, total_elevation_gain_m,
         total_elevation_loss_m, total_activities) =
        (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count)
    FROM usage u WHERE u.kind = 'rotation' AND u.id = cm.id
      AND (cm.is_active IS TRUE OR cm.last_swapped_at IS NOT NULL)
      AND (cm.total_distance_m, cm.total_moving_time_s, cm.total_time_s, cm.total_elevation_gain_m,
           cm.total_elevation_loss_m, cm.total_activities) IS DISTINCT FROM
          (u.distance_m, u.moving_time_s, u.time_s, u.elevation_gain_m, u.elevation_loss_m, u.activities_count);
END
$gear_fusion_usage$;
