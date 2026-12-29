DELETE FROM skadia_rules.routine WHERE signature='public.skadia_document_source(uuid)';
DROP FUNCTION public.skadia_document_source(uuid);
