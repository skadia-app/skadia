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
    -- Only activities that count in the statistics, each recording once. The
    -- legs of a multisport activity are samples, not the whole and not the
    -- changes between the disciplines (hasSportSQL in the API).
    AND a.sport_type <> 'transition'
    AND EXISTS (
        SELECT 1 FROM skadia_counted_activities counted
        WHERE counted.activity_id = a.id AND counted.user_id IS NOT DISTINCT FROM a.user_id
          AND counted.is_unit AND counted.in_totals
    )
ORDER BY a.started_at DESC, a.id
LIMIT 2000
