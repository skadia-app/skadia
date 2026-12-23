-- Efforts and segments there were before the rules for private zones are
-- checked once, in the background and per account. Nothing is held back until
-- then: with many accounts, all leaderboards would be empty for a long time.

-- The segment of the row belongs to the account and is checked against its
-- zones once, together with the efforts of the account on it.
ALTER TABLE segment_effort_zone_checks ADD COLUMN check_segments boolean NOT NULL DEFAULT false;

INSERT INTO segment_effort_zone_checks AS q (user_id, segment_id, hold, check_segments)
SELECT z.user_id, s.segment_id, false, bool_or(s.own)
FROM (SELECT DISTINCT user_id FROM user_privacy_zones WHERE is_active) z
CROSS JOIN LATERAL (
    SELECT segment_id, false AS own FROM segment_efforts WHERE user_id = z.user_id AND superseded_at IS NULL
    UNION ALL
    SELECT id, true FROM segments WHERE created_by = z.user_id AND COALESCE(visibility, 'public') <> 'private'
) s
GROUP BY z.user_id, s.segment_id
ON CONFLICT (user_id, segment_id) DO UPDATE SET check_segments = q.check_segments OR EXCLUDED.check_segments;

-- The counts now leave out a ride whose main recording is not public, even if
-- another recording of it is. The ranks and counts of these segments are due.
INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold, ranks_due)
SELECT DISTINCT se.user_id, se.segment_id, false, true
FROM (
    SELECT rgm.group_id
    FROM recording_group_members rgm
    JOIN activities a ON a.id = rgm.activity_id
    GROUP BY rgm.group_id
    HAVING bool_or(a.visibility = 'public') AND NOT bool_and(a.visibility = 'public')
) mixed
JOIN recording_group_members rgm ON rgm.group_id = mixed.group_id
JOIN segment_efforts se ON se.activity_id = rgm.activity_id AND se.superseded_at IS NULL
ON CONFLICT (user_id, segment_id) DO UPDATE SET ranks_due = true;
