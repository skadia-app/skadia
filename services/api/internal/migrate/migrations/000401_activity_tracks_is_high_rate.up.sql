-- Track whether activity_tracks.track_full contains sub-second high-rate GPS
-- vertices extracted at import time (false for 1 Hz tracks and rebuilt tracks).
ALTER TABLE activity_tracks
    ADD COLUMN IF NOT EXISTS is_high_rate BOOLEAN NOT NULL DEFAULT false;
