-- The assistant can record a night that is not stored yet. Until now it could
-- only change the values of a stored one.
UPDATE skadia_rules.tool_limit SET insert_columns = '{user_id,calendar_date,sleep_start_utc,sleep_end_utc,
        deep_seconds,light_seconds,rem_seconds,awake_seconds,score_overall,score_quality,score_duration,score_deep,
        score_rem,respiration_avg,awake_count,restless_moments,avg_sleep_stress,source_type,extra_data,score_light,
        score_awake_time,score_awakenings,score_combined_awake,score_restlessness,score_interruptions,score_recovery,
        metric_meta}'
WHERE rel = 'health_sleep';

-- The table gets its rights again with the next installation step.
DELETE FROM skadia_rules.applied WHERE rel = 'health_sleep';
