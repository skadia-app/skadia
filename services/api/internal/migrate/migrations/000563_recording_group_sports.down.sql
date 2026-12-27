SET LOCAL lock_timeout = '500ms';

DROP TRIGGER trg_remember_legacy_recording_sport ON public.recording_groups;
DROP FUNCTION public.remember_legacy_recording_sport();
DROP TRIGGER trg_group_sports_reopen_on_move ON public.recording_group_members;
DROP TRIGGER trg_move_recording_group_sport ON public.recording_group_members;
DROP FUNCTION public.move_recording_group_sport();
DROP TRIGGER trg_group_sports_reopen ON public.recording_group_members;
DROP FUNCTION public.reopen_recording_group_sports();
DROP FUNCTION public.classify_recording_group_sports(uuid, uuid[]);

DROP FUNCTION public.recording_sport_snapshot(text, text, boolean, boolean);
DROP INDEX public.recording_group_sports_due;
ALTER TABLE public.recording_group_members
    DROP COLUMN sport_sync, DROP COLUMN sport_from_rule, DROP COLUMN sport_baseline;
ALTER TABLE public.recording_groups
    DROP COLUMN sport_choice, DROP COLUMN sport_retry_at, DROP COLUMN sport_attempts;

DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE format('REVOKE SELECT (group_id, activity_id, is_fused) ON public.recording_group_members FROM %I', reader);
    EXECUTE format('GRANT SELECT ON public.recording_group_members TO %I', reader);
END $$;
