-- The access to another service, whose sign-in the plan cannot repeat, and a
-- finished conversation, without a language model that would answer or pass
-- the check that lets an account choose it.
INSERT INTO komoot_credentials (user_id, email, encrypted_password, sync_enabled) VALUES ('$a$', 'route@example.invalid', 'synthetic', true);
INSERT INTO llm_user_config (user_id, role, model_name) VALUES ('$a$', 'tool_agent', 'synthetic-other');
WITH chat AS (
	INSERT INTO chat_sessions (user_id, title) VALUES ('$a$', 'Synthetic chat') RETURNING id
), message AS (
	INSERT INTO chat_messages (session_id, role, content) SELECT id, 'user', 'Synthetic question' FROM chat
), question AS (
	INSERT INTO agent_confirmations (session_id, tool_call_id, user_id, action_id, tool_name, metadata, expires_at)
	SELECT id, 'synthetic', '$a$', 'synthetic', 'synthetic', '{"confirmation_id": "synthetic", "interactive": true}', now() + interval '1 hour' FROM chat
), notice AS (
	INSERT INTO notifications (user_id, category, title, read)
	VALUES ('$a$', 'synthetic', 'Synthetic notice', false), ('$a$', 'synthetic', 'Synthetic second notice', false) RETURNING id, title
)
SELECT 'chat', id FROM chat UNION ALL SELECT 'notice', id FROM notice WHERE title = 'Synthetic notice';
