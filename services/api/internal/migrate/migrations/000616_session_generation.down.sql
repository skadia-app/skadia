DELETE FROM skadia_rules.purpose WHERE task='admin' AND rel='auth_codes';
UPDATE skadia_rules.purpose SET rights=replace(rights, '(session_generation,', '(')
    WHERE task='admin' AND rel='users';
UPDATE skadia_rules.purpose SET rights=replace(rights, 'SELECT (id,session_generation,', 'SELECT (id,')
    WHERE task IN ('signin','admin') AND rel='users';

UPDATE skadia_rules.tool_limit SET hidden=array_remove(hidden, 'session_generation') WHERE rel='users';

-- The generated view of the accounts includes the column.
SELECT skadia_rules.release('users', 'auth_codes');
ALTER TABLE public.users DROP COLUMN session_generation;
SELECT skadia_rules.restore();
