DO $$
DECLARE item skadia_rules.routine;
BEGIN
    FOR item IN DELETE FROM skadia_rules.routine WHERE signature IN (
        'public.recording_sport_snapshot(text,text,boolean,boolean)',
        'public.counting_carry_exclusions(uuid,uuid,uuid[])',
        'public.classify_recording_group_sports(uuid,uuid[])') RETURNING * LOOP
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %s', item.signature, skadia_rules.names(item.callers));
    END LOOP;
END
$$;
