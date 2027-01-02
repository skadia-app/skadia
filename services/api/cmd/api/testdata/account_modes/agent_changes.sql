-- What a connected program asked for with its key, which the plan does not use.
WITH slots AS (
	INSERT INTO agent_audit_log (user_id, session_id, tool_call_id, tool_name, args, result_status)
	SELECT '$a$', '$agent$', 'operation:' || encode(sha256(convert_to('synthetic-' || name, 'UTF8')), 'hex'), 'create_tag', '{}', 'pending' FROM unnest(ARRAY['change', 'unwanted']) name
	RETURNING id, CASE tool_call_id WHEN 'operation:' || encode(sha256(convert_to('synthetic-change', 'UTF8')), 'hex') THEN 'change' ELSE 'unwanted' END AS name
), changes AS (
	INSERT INTO agent_operations (audit_id, user_id, access_id, access_name, request_id, fingerprint, read_scopes, needs_approval, summary, expires_at, request, preview, preview_hash)
	SELECT id, '$a$', '$agent$', 'Synthetic agent renamed', 'synthetic-' || name, 'synthetic', '{tags}', true, 'Synthetic change', now() + interval '7 days',
		convert_to('{"name":"Synthetic label ' || name || '"}', 'UTF8'), '{}', 'synthetic' FROM slots
)
SELECT name, id FROM slots;
