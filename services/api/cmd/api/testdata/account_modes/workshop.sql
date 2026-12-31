-- An account whose equipment is in the workshop, as the takeover leaves it,
-- and the notice of an import that brought another history.
INSERT INTO workshop_accounts (user_id, taken_over_at) VALUES ('$b$', '2026-11-20T08:00:00Z')
ON CONFLICT (user_id) DO UPDATE SET taken_over_at = EXCLUDED.taken_over_at;
WITH notice AS (
	INSERT INTO workshop_restore_notices (user_id, archive, reason) VALUES ('$b$', 'synthetic', 'history_differs') RETURNING id
)
SELECT 'notice', id::text FROM notice UNION ALL SELECT 'revision', revision::text FROM workshop_accounts WHERE user_id = '$b$';
