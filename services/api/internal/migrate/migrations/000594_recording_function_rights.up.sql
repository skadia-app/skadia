-- An account runs these functions itself, in its imports and when it merges
-- recording groups. They have the rights of their caller and touch only
-- tables an account writes anyway, so they reach nothing of another account.
INSERT INTO skadia_rules.routine(signature, callers) VALUES
    -- Describes the sport of one recording from its arguments, without a table.
    ('public.recording_sport_snapshot(text,text,boolean,boolean)', '{account}'),
    -- Carries the exclusions of earlier primary recordings to the new one of a merged group.
    ('public.counting_carry_exclusions(uuid,uuid,uuid[])', '{account}'),
    -- Settles the sport choice of the groups an archive restore brought back.
    ('public.classify_recording_group_sports(uuid,uuid[])', '{account}');
