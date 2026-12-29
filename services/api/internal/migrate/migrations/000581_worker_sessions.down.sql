DELETE FROM skadia_rules.routine WHERE signature IN (
    'public.skadia_writer_gone(text,inet)', 'public.skadia_reap_worker_sessions(double precision)');
DROP FUNCTION public.skadia_writer_gone(text,inet), public.skadia_reap_worker_sessions(double precision);
