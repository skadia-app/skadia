-- Older Garmin imports stored coarse gear types. A later import corrects such
-- an item once. The flag marks items whose type is no longer up for correction:
-- classified from a specific Garmin type or changed by the user.
ALTER TABLE gear ADD COLUMN garmin_type_settled BOOLEAN NOT NULL DEFAULT false;

COMMENT ON COLUMN gear.garmin_type_settled IS
    'True when Garmin imports no longer correct type, scope and modifiers of this item';
