-- Re-checks of the governed totals in the derived recompute queue.
--
-- A change of a check input (recording group membership, sport or indoor
-- flags, lifts, a device merge, a removed device rule or device) asks for a
-- re-check of the governed totals of the affected activities. The request
-- is written as a queue row in the same transaction as the input change, so
-- it survives a crash or restart between the commit and the re-check, and
-- the stream_recompute lease job that drains the user's rows runs it.
--
-- recheck_totals: re-evaluate the governed totals first. recompute_derived:
-- recompute the results derived from the effective stream. A re-check that
-- changes the totals sets recompute_derived in its own transaction. Every
-- row asks for at least one of the two. Rows written before this migration
-- ask for the derived recompute only (the defaults).

ALTER TABLE activity_derived_recompute_queue
    ADD COLUMN recheck_totals    BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN recompute_derived BOOLEAN NOT NULL DEFAULT true,
    ADD CONSTRAINT activity_derived_recompute_queue_work
        CHECK (recheck_totals OR recompute_derived);
