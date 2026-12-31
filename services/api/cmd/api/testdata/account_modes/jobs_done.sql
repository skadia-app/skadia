-- The account of an older version has the newer form.
DO $$ BEGIN
	ASSERT (SELECT taken_over_at IS NOT NULL FROM workshop_accounts WHERE user_id = '$a$'), 'takeover';
END $$;
SELECT 'jobs', 'done';
