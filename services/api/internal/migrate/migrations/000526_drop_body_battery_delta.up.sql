-- Imports stored another value of the stress message in this column. Garmin
-- sensor files do not contain the change of the Body Battery, and nothing reads
-- the column any more.
ALTER TABLE health_monitoring_samples DROP COLUMN IF EXISTS body_battery_delta;
