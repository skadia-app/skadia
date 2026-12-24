-- Rank and count every ridden segment again, each once, on behalf of any of its
-- riders: the ranks and counts now follow skadia_activity_contributions. This
-- is a migration of its own, so that the locks of the previous one are short.
INSERT INTO public.counting_changes (user_id, segment_ids)
SELECT DISTINCT ON (se.segment_id) se.user_id, ARRAY[se.segment_id]
FROM public.segment_efforts se
WHERE se.superseded_at IS NULL
ORDER BY se.segment_id;
