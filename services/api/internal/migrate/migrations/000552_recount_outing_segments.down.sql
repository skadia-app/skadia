-- The previous version ranks and counts all efforts again.
INSERT INTO public.counting_changes (user_id, segment_ids)
SELECT DISTINCT ON (se.segment_id) se.user_id, ARRAY[se.segment_id]
FROM public.segment_efforts se
WHERE se.superseded_at IS NULL
ORDER BY se.segment_id;
