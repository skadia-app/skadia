DROP TRIGGER IF EXISTS trg_activity_tags_user_match ON activity_tags;
DROP FUNCTION IF EXISTS activity_tags_user_match();

-- Column defaults (false) predate this migration and stay in place.
ALTER TABLE activities
    ALTER COLUMN is_round_trip DROP NOT NULL,
    ALTER COLUMN hide_map DROP NOT NULL,
    ALTER COLUMN is_indoor DROP NOT NULL;
