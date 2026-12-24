-- A trim or split changes which part of a recording an activity shows. The
-- track follows in the same transaction. What is derived from the track and
-- from the recorded points (heatmap, places, surfaces, lifts) follows in the
-- stream_recompute job.
--
-- rebuild_track_at is the time of the last such request, NULL without one. The
-- job clears it after the rebuild unless a later request replaced it, so a
-- crash repeats the rebuild and a re-check that the rebuild itself queues does
-- not. A rebuild that keeps failing stays queued: retry_at is the earliest time
-- of its next attempt.

ALTER TABLE activity_derived_recompute_queue
    ADD COLUMN rebuild_track_at TIMESTAMPTZ,
    ADD COLUMN retry_at TIMESTAMPTZ,
    ADD CONSTRAINT activity_derived_recompute_queue_rebuild
        CHECK (rebuild_track_at IS NULL OR recompute_derived);
