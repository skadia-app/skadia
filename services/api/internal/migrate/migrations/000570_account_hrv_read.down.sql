DO $$
DECLARE item skadia_rules.routine;
BEGIN
    DELETE FROM skadia_rules.routine
    WHERE signature='public.health_hrv_days(uuid,date,date,text,timestamptz)'
    RETURNING * INTO STRICT item;
    EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %s', item.signature, skadia_rules.names(item.callers));
END
$$;
SELECT skadia_rules.extras();
