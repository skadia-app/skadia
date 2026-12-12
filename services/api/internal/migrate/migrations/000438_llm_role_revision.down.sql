DROP TRIGGER llm_role_revision ON llm_system_config;
DROP FUNCTION bump_llm_role_revision();
ALTER TABLE llm_system_config
  DROP COLUMN reasoning_effort,
  DROP COLUMN revision;
