DO $$
BEGIN
    EXECUTE pg_catalog.format(
        'REVOKE SELECT (user_id, enable_auto_naming, auto_title_display_policy) ON public.user_enrichment_settings FROM %I',
        public.skadia_db_role('skadia_readonly'));
    DROP POLICY reader_activity_title_settings ON public.user_enrichment_settings;
END $$;
