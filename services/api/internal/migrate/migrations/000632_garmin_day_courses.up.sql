-- The curves of the day join the health values of a Garmin account. They are on for
-- whoever has all the other kinds on, and off without rows.
INSERT INTO garmin_health (user_id, kind, enabled, due_at)
SELECT h.user_id, curve, true, now()
FROM (SELECT user_id FROM garmin_health
      WHERE enabled AND kind IN ('daily', 'sleep', 'hrv', 'weight', 'fitness_age')
      GROUP BY user_id HAVING count(*) = 5) h
CROSS JOIN unnest(ARRAY['heart_rate', 'body_battery', 'oxygen']) curve
ON CONFLICT (user_id, kind) DO NOTHING;
