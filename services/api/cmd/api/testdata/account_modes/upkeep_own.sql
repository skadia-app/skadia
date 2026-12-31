-- What the routes without a job of their own have done, for their caller alone.
DO $$ BEGIN
	ASSERT (SELECT array_agg(DISTINCT user_id) = ARRAY['$admin$']::uuid[] FROM heatmap_lines), 'heatmap';
	ASSERT (SELECT array_agg(DISTINCT user_id) = ARRAY['$admin$']::uuid[] FROM activities WHERE timezone IS NOT NULL), 'time zones';
	ASSERT (SELECT array_agg(DISTINCT user_id) = ARRAY['$admin$']::uuid[] FROM activities WHERE sunrise_at IS NOT NULL), 'sunrise';
	ASSERT (SELECT array_agg(id) = ARRAY['$admin$']::uuid[] FROM users WHERE max_hr_detected_bpm = 171), 'heart rate';
END $$;
-- The new heart rate has had the training load calculated already.
UPDATE activities SET computed_tss = 1;
SELECT 'upkeep', 'own';
