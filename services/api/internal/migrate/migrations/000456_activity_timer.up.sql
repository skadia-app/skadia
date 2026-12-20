-- A missing summary must remain distinguishable from a stopped timer.
ALTER TABLE activities ADD COLUMN timer_time_s integer
    CHECK (timer_time_s >= 0 AND timer_time_s <= elapsed_time_s);
