-- The dropped values were wrong and do not come back.
ALTER TABLE health_monitoring_samples ADD COLUMN IF NOT EXISTS body_battery_delta SMALLINT;
