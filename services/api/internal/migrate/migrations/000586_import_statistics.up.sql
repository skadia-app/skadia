-- ANALYZE can report success while skipping tables the caller does not own.
CREATE FUNCTION public.skadia_analyze_imports() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    ANALYZE public.activities, public.activity_fusion_memberships, public.recording_groups, public.recording_group_members;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_analyze_imports() FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('public.skadia_analyze_imports()', '{upkeep}');
