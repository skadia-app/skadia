-- The requests for a single day that were sent to Garmin within the last hour,
-- of all kinds of health values together.
ALTER TABLE garmin_connections ADD COLUMN day_requests timestamptz[] NOT NULL DEFAULT '{}';
