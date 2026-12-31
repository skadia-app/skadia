-- What a watch export and the stored analyses leave behind for one account.
-- Dates count back from the day of the run, because the pages show a window
-- that ends today.
INSERT INTO health_daily_summary (user_id, calendar_date, total_steps, resting_heart_rate, stress_avg)
SELECT '$a$', date '$day$' - n, 9000 + n, 50 + n % 5, 20 + n FROM generate_series(1, 14) n;
INSERT INTO health_sleep (user_id, calendar_date, sleep_start_utc, sleep_end_utc, deep_seconds, light_seconds, rem_seconds, awake_seconds, score_overall)
SELECT '$a$', date '$day$' - n, date '$day$' - n - interval '2 hours', date '$day$' - n + interval '6 hours', 5000, 15000, 6000, 700, 71 + n FROM generate_series(1, 14) n;
INSERT INTO health_blood_pressure (user_id, measured_at_utc, systolic, diastolic, pulse) VALUES ('$a$', date '$day$' - 1, 121, 81, 61);
INSERT INTO health_weight_entries (user_id, measured_at_utc, weight_g) VALUES ('$a$', date '$day$' - 1, 70707);
INSERT INTO health_fitness_age (user_id, calendar_date, fitness_age) VALUES ('$a$', date '$day$' - 1, 33.5);
INSERT INTO health_hrv_night_values (user_id, ts, rmssd_ms, calendar_date)
SELECT '$a$', date '$day$' - n + interval '1 hour', 40 + n, date '$day$' - n FROM generate_series(1, 14) n;
INSERT INTO health_readiness_scores (user_id, calendar_date, score, level, hrv_weekly_avg_ms) VALUES ('$a$', date '$day$' - 1, 66, 'synthetic', 45.5);
INSERT INTO health_training_load (user_id, calendar_date, atl_acute, ctl_chronic, acwr_pct) VALUES ('$a$', date '$day$' - 1, 51.5, 41.5, 124);
INSERT INTO health_stress_snapshots (user_id, measured_at_utc, stress_level) VALUES ('$a$', date '$day$' - 1, 29);
INSERT INTO health_spo2_snapshots (user_id, measured_at_utc, spo2_pct) VALUES ('$a$', date '$day$' - 1, 97);
INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, sdrr_ms, title) VALUES ('$a$', date '$day$' - 1, 47.5, 57.5, 'Synthetic snapshot');
INSERT INTO health_monitoring_samples (user_id, ts, heart_rate, stress)
SELECT '$a$', date '$day$' - 1 + n * interval '1 minute', 60 + n, 20 + n FROM generate_series(1, 5) n;
INSERT INTO pmc_daily (user_id, date, tss, ctl, atl, tsb, sport_group)
SELECT '$a$', date '$day$' - n, 60, 41.5, 51.5, -10, '__combined__' FROM generate_series(1, 14) n
ON CONFLICT (user_id, date, sport_group) DO UPDATE SET tss = EXCLUDED.tss, ctl = EXCLUDED.ctl, atl = EXCLUDED.atl, tsb = EXCLUDED.tsb;
INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, zone_high, seconds)
VALUES ('$ride$', 'hr', 1, 120, 240), ('$ride$', 'hr', 2, 150, 60);
UPDATE activity_streams SET heart_rate = 120 + extract(second FROM time)::int % 30, power_w = 180, glucose_mg_dl = 95 WHERE activity_id = '$ride$';
INSERT INTO activity_rr_intervals (activity_id, seq, rr_ms) SELECT '$ride$', n, 800 + n % 37 FROM generate_series(1, 600) n;
INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json) VALUES
('$a$', '$from$', '$ride$', 'hrv.rmssd', 42.5, NULL),
('$a$', '$from$', '$ride$', 'tsfel.full_blob', NULL, '{"synthetic_feature": 1.5}');
INSERT INTO analytics_cache (user_id, cache_key, data, computed_at)
SELECT '$a$', key, jsonb_build_object('synthetic', key), '2026-11-04T10:00:00Z'
FROM unnest('{anomalies_v2,correlations_v2,clusters,correlations,readiness}'::text[]) key;
INSERT INTO analytics_cache (user_id, cache_key, data, computed_at)
VALUES ('$a$', 'anomalies', '[{"date": "2026-11-03", "severity": "synthetic", "details": [{"metric": "resting_hr", "value": 77.5, "baseline_mean": 51, "baseline_std": 2, "zscore": 3.5}]}]', '2026-11-04T10:00:00Z'),
('$a$', 'changepoints.resting_hr', '[{"date": "2026-11-03", "synthetic": 17}]', '2026-11-04T10:00:00Z'),
('$a$', 'projection', '{"slope": 0.1, "current_ctl": 41.5, "projected_ctl_28d": 44.5, "trend": "rising", "trend_key": "rising", "data_points": 14}', '2026-11-04T10:00:00Z');
UPDATE activities SET computed_tss = 63, sport_type = 'running', running_form_tier = 2, running_form_duty_factor = 0.31, running_form_vertical_ratio = 7.7 WHERE id = '$ride$';
WITH workout AS (
	INSERT INTO workouts (user_id, name, sport, source_hash) VALUES ('$a$', 'Synthetic workout', 2, 'synthetic') RETURNING id
), step AS (
	INSERT INTO workout_steps (workout_id, message_index, step_name) SELECT id, 0, 'Synthetic step' FROM workout
)
SELECT 'workout', id FROM workout;
