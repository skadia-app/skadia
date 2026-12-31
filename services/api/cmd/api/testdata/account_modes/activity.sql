-- What only a recording device delivers: laps, sets, dives, sensors and more
-- for the activity of the plan. The last statement names the created objects.
INSERT INTO activity_detected_laps (activity_id, lap_number, start_time, end_time, elapsed_time_s, distance_m)
VALUES ('$act$', 1, '2026-11-03T08:00:00Z', '2026-11-03T08:05:00Z', 300, 1111);
INSERT INTO activity_dive_settings (activity_id, gf_low, gf_high, water_type, water_density, deco_model, po2_warn, po2_critical, po2_deco,
	safety_stop_enabled, safety_stop_time_s, repeat_dive_interval_s, ccr_low_setpoint, ccr_low_setpoint_depth_m, ccr_high_setpoint, ccr_high_setpoint_depth_m)
VALUES ('$act$', 31, 81, 'fresh', 1000, 'synthetic', 1.4, 1.6, 1.6, true, 180, 600, 0.7, 6, 1.3, 21);
INSERT INTO activity_dive_gases (activity_id, gas_index, oxygen_pct, helium_pct, status, mode) VALUES ('$act$', 0, 32, 3, 'enabled', 'synthetic');
INSERT INTO activity_events (activity_id, timestamp, event, event_type, data) VALUES ('$act$', '2026-11-03T08:01:01Z', 42, 3, 5151);
INSERT INTO activity_hr_data (activity_id, timestamp, filtered_bpm) VALUES ('$act$', '2026-11-03T08:01:02Z', '{121,122}');
INSERT INTO activity_jumps (activity_id, timestamp, distance_m, height_m, hang_time_s, score) VALUES ('$act$', '2026-11-03T08:01:03Z', 4.5, 1.5, 0.5, 77);
INSERT INTO activity_laps (activity_id, message_index, start_time, end_time, lap_trigger, total_elapsed_time_s, total_distance_m)
VALUES ('$act$', 0, '2026-11-03T08:00:00Z', '2026-11-03T08:05:00Z', 'synthetic', 300, 1212);
INSERT INTO activity_segment_laps (activity_id, message_index, start_time, name, total_elapsed_time_s) VALUES ('$act$', 0, '2026-11-03T08:00:00Z', 'Synthetic lap', 3131);
INSERT INTO activity_sets (activity_id, message_index, start_time, duration_s, set_type, repetitions, weight_kg) VALUES ('$act$', 0, '2026-11-03T08:00:00Z', 40, 1, 13, 21.5);
INSERT INTO activity_splits (activity_id, message_index, split_type, start_time, end_time, total_elapsed_time_s) VALUES ('$act$', 0, 'synthetic_split', '2026-11-03T08:00:00Z', '2026-11-03T08:05:00Z', 300);
INSERT INTO activity_split_summaries (activity_id, message_index, split_type, num_splits) VALUES ('$act$', 0, 'synthetic_split', 1);
INSERT INTO activity_lengths (activity_id, message_index, start_time, end_time, total_elapsed_time_s, swim_stroke, length_type) VALUES ('$act$', 0, '2026-11-03T08:00:00Z', '2026-11-03T08:01:00Z', 60, 'synthetic_stroke', 'active');
INSERT INTO activity_climb_pro_events (activity_id, timestamp, event_type, climb_number, climb_category, current_dist_m) VALUES ('$act$', '2026-11-03T08:02:00Z', 'start', 1, 2, 717);
INSERT INTO activity_intervals (activity_id, segment_num, start_time, end_time, duration_s, avg_power_w, intensity) VALUES ('$act$', 1, '2026-11-03T08:00:00Z', '2026-11-03T08:05:00Z', 300, 212, 'synthetic_hard');
INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, zone_high, seconds) VALUES ('$act$', 'hr', 1, 120, 240), ('$act$', 'hr', 2, 150, 60);
INSERT INTO activity_stops (activity_id, started_at, ended_at, duration_s, location, poi_type, poi_name)
VALUES ('$act$', '2026-11-03T08:02:00Z', '2026-11-03T08:18:00Z', 960, ST_SetSRID(ST_MakePoint(1.002, 1.004), 4326), 'restaurant', 'Synthetic inn');
UPDATE activity_streams SET developer_fields = '{"synthetic_4242": 1}' WHERE activity_id = '$act$';
INSERT INTO health_daily_summary (user_id, calendar_date, total_steps, resting_heart_rate) VALUES ('$a$', '2026-11-03', 9191, 51);
WITH device AS (
	INSERT INTO devices (user_id, type, manufacturer, product_name, serial_number, first_seen_at, last_seen_at)
	VALUES ('$a$', 'recorder', 'synthetic', 'Synthetic recorder', 4711, '2026-11-03T08:00:00Z', '2026-11-03T08:20:00Z') RETURNING id
), sensor AS (
	INSERT INTO activity_sensors (activity_id, device_index, source_type, manufacturer, product_name, device_id)
	SELECT '$act$', 0, 'local', 'synthetic', 'Synthetic sensor', id FROM device
), used AS (
	UPDATE activities SET recording_device_id = (SELECT id FROM device) WHERE id = '$act$'
)
SELECT 'device', id FROM device;
