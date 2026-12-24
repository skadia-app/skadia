DROP TRIGGER IF EXISTS counting_changes_account ON users;
DROP FUNCTION IF EXISTS counting_changes_from_account();

-- Without the trigger, nothing refreshes the segments of an account when it is
-- restored. Queue those of every deleted account and of every account whose
-- change is still pending. The nil UUID matches no activity, and the job takes
-- the segments from the row.
INSERT INTO counting_changes (user_id, activity_id, segment_ids)
SELECT ridden.user_id, '00000000-0000-0000-0000-000000000000', ARRAY[ridden.segment_id]
FROM (SELECT DISTINCT se.user_id, se.segment_id
      FROM segment_efforts se
      JOIN users u ON u.id = se.user_id
      WHERE se.superseded_at IS NULL
        AND (u.deleted_at IS NOT NULL
             OR EXISTS (SELECT FROM counting_changes c
                        WHERE c.user_id = u.id AND c.activity_id IS NULL AND c.segment_ids = '{}'))) ridden;
DELETE FROM counting_changes WHERE activity_id IS NULL AND segment_ids = '{}';
UPDATE counting_changes SET activity_id = '00000000-0000-0000-0000-000000000000' WHERE activity_id IS NULL;
ALTER TABLE counting_changes ALTER COLUMN activity_id SET NOT NULL;
COMMENT ON COLUMN counting_changes.activity_id IS NULL;
