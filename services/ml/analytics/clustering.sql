-- Match GetUserProfile and UserProfile.EffectiveMaxHR. The formula uses
-- calendar years and truncates to whole beats per minute.
SELECT a.id,
       COALESCE(a.elapsed_time_s, 0) AS elapsed_s,
       COALESCE(a.avg_heart_rate, 0) AS avg_hr,
       CASE
           WHEN u.max_hr_bpm > 0 THEN u.max_hr_bpm
           WHEN u.max_hr_detected_bpm > 0 THEN u.max_hr_detected_bpm
           WHEN u.birth_date IS NOT NULL THEN
               trunc(208 - 0.7 * (extract(year FROM CURRENT_DATE) - extract(year FROM u.birth_date)))::int
           ELSE 220
       END AS max_hr,
       COALESCE(a.elevation_gain_m, 0) AS elevation_m,
       COALESCE(a.avg_power_w, 0) AS power_w,
       u.locale
FROM activities a
JOIN users u ON u.id = a.user_id
WHERE a.user_id = $1::uuid AND a.elapsed_time_s > 0
    -- Count each recording once. The API owns this rule (activity_visibility.go)
    -- and tests that both copies match.
    AND NOT a.is_group_secondary
    AND NOT EXISTS (
        SELECT 1 FROM activities source
        JOIN activity_fusion_memberships fm
          ON fm.source_id = source.id AND fm.user_id = source.user_id
        JOIN activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
        WHERE source.user_id = a.user_id AND source.id IN (a.id, a.parent_id)
          AND (source.parent_id = fm.merged_id
               OR (source.parent_id IS NULL AND NOT (merged.is_group_secondary AND EXISTS (
                   SELECT 1 FROM recording_group_members sm
                   JOIN recording_group_members mm ON mm.group_id = sm.group_id
                   WHERE sm.activity_id = source.id AND mm.activity_id = merged.id
               ))))
    )
    AND NOT EXISTS (
        SELECT 1 FROM activities parent
        WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
          AND parent.is_group_secondary
    )
ORDER BY a.started_at DESC, a.id
LIMIT 2000
