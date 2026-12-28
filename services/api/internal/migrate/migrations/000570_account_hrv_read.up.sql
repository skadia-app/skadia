-- This invoker function reads the caller's snapshots and night values.
INSERT INTO skadia_rules.routine(signature,callers)
VALUES ('public.health_hrv_days(uuid,date,date,text,timestamptz)','{account,tool_rw,tool_ro}');
