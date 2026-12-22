ALTER TABLE health_daily_summary
    ADD COLUMN IF NOT EXISTS resting_heart_rate_7d_avg INTEGER;

COMMENT ON COLUMN health_daily_summary.resting_heart_rate_7d_avg IS
    'Platform-reported 7-day rolling mean resting heart rate (reference only; never used as the daily resting_heart_rate).';
