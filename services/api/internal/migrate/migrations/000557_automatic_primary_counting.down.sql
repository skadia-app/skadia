-- Settings already carried to an activity remain its own settings.
DROP TRIGGER counting_on_automatic_primary ON public.recording_groups;
DROP FUNCTION public.counting_on_automatic_primary();
DROP TABLE public.counting_companion_changes;
