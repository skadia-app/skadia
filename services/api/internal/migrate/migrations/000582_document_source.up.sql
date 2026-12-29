-- Resolve one notification against the document and its current file.
CREATE FUNCTION public.skadia_document_source(uuid)
RETURNS TABLE(owner_id uuid, file_id text, same_owner boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT d.user_id, coalesce(d.file_id::text,''), d.file_id IS NULL OR f.user_id = d.user_id
      FROM public.gear_documents d
      LEFT JOIN public.user_files f ON f.id = d.file_id
     WHERE d.id = $1
$$;
REVOKE ALL ON FUNCTION public.skadia_document_source(uuid) FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('public.skadia_document_source(uuid)', '{jobs}');
