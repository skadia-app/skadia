-- Ending all sessions of an account raises the number. An access token names
-- the number it was issued under and is refused once the account has another.
-- Tokens without a number belong to 0.
ALTER TABLE public.users ADD COLUMN session_generation integer NOT NULL DEFAULT 0;
COMMENT ON COLUMN public.users.session_generation IS
    'goes up when all sessions of the account end; access tokens of an earlier generation are refused';

DO $$
DECLARE item record; original text; revised text;
BEGIN
    FOR item IN SELECT * FROM (VALUES
        ('signin', 'SELECT (id,', 'SELECT (id,session_generation,'),
        ('admin', 'SELECT (id,', 'SELECT (id,session_generation,'),
        ('admin', 'UPDATE (', 'UPDATE (session_generation,')
    ) AS rights(task, old_text, new_text) LOOP
        SELECT p.rights INTO STRICT original FROM skadia_rules.purpose p WHERE p.task=item.task AND p.rel='users';
        revised := replace(original, item.old_text, item.new_text);
        IF revised IS NOT DISTINCT FROM original THEN
            RAISE EXCEPTION 'Unexpected rights of % on users', item.task;
        END IF;
        UPDATE skadia_rules.purpose p SET rights=revised WHERE p.task=item.task AND p.rel='users';
    END LOOP;
END
$$;

-- An administrator who ends the sessions of an account also ends its sign-ins
-- that wait for their code exchange.
INSERT INTO skadia_rules.purpose(task,rel,rights) VALUES ('admin','auth_codes','SELECT (user_id), DELETE');

-- The assistant's own queries have no use for it.
UPDATE skadia_rules.tool_limit SET hidden=array_append(hidden, 'session_generation') WHERE rel='users';
