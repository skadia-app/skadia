DROP TABLE IF EXISTS agent_rate_limits;
DROP TABLE IF EXISTS agent_confirmations;

ALTER TABLE chat_messages
    DROP COLUMN IF EXISTS is_error,
    DROP COLUMN IF EXISTS metadata;
