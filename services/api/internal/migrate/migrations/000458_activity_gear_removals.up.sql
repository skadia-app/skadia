-- Gear a user took off an activity. Imports must not add it again. The entry
-- goes away when the user assigns the item to the activity again.
CREATE TABLE activity_gear_removals (
    activity_id UUID NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    gear_id     UUID NOT NULL REFERENCES gear(id) ON DELETE CASCADE,
    removed_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (activity_id, gear_id)
);

CREATE INDEX idx_activity_gear_removals_gear ON activity_gear_removals (gear_id);

SELECT public.skadia_request_policy('public.activity_gear_removals', false);
